package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"
)

/**
 * Web Push 协议实现（不依赖第三方 webpush 库，仅标准库 + x/crypto/hkdf）：
 * - VAPID：ES256 签名的 JWT（RFC 8292），默认有效期 12 小时
 * - 消息加密：RFC 8291 / aes128gcm 单记录（Content-Encoding: aes128gcm）
 * 订阅端（浏览器 PushManager）提供的 p256dh（65 字节未压缩公钥）与 auth（16 字节）
 * 都是 base64url（无填充）编码。
 */

type vapidKeys struct {
	Pub  []byte // 65 字节未压缩 P-256 公钥
	Priv *ecdsa.PrivateKey
}

func b64uEnc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func b64uDec(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}

func parseVAPIDKeys(pubB64, privB64 string) (*vapidKeys, error) {
	pub, err := b64uDec(pubB64)
	if err != nil {
		return nil, fmt.Errorf("vapid 公钥不是有效的 base64url: %w", err)
	}
	privRaw, err := b64uDec(privB64)
	if err != nil {
		return nil, fmt.Errorf("vapid 私钥不是有效的 base64url: %w", err)
	}
	if len(pub) != 65 || pub[0] != 4 {
		return nil, errors.New("vapid 公钥必须是 65 字节未压缩 P-256 点")
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), pub)
	if x == nil {
		return nil, errors.New("vapid 公钥不在 P-256 曲线上")
	}
	if len(privRaw) == 0 || len(privRaw) > 32 {
		return nil, errors.New("vapid 私钥长度不正确")
	}
	d := new(big.Int).SetBytes(privRaw)
	if d.Sign() <= 0 {
		return nil, errors.New("vapid 私钥无效")
	}
	return &vapidKeys{
		Pub:  pub,
		Priv: &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, D: d},
	}, nil
}

func generateVAPIDKeys() (*vapidKeys, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	pub := elliptic.Marshal(elliptic.P256(), priv.X, priv.Y)
	return &vapidKeys{Pub: pub, Priv: priv}, nil
}

func (k *vapidKeys) pubB64() string { return b64uEnc(k.Pub) }

func (k *vapidKeys) privB64() string {
	d := make([]byte, 32)
	k.Priv.D.FillBytes(d)
	return b64uEnc(d)
}

type vapidClaims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub"`
}

/** 生成 VAPID 鉴权头：vAPID t=<ES256 JWT>, k=<应用服务器公钥> */
func vapidAuthorization(vk *vapidKeys, endpoint, subject string, now time.Time) (string, error) {
	if vk == nil || vk.Priv == nil {
		return "", errors.New("缺少 VAPID 密钥")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("推送端点不是有效的 HTTPS 地址")
	}
	header := b64uEnc([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claimsBytes, err := json.Marshal(vapidClaims{Aud: u.Scheme + "://" + u.Host, Exp: now.Add(12 * time.Hour).Unix(), Sub: subject})
	if err != nil {
		return "", err
	}
	payload := b64uEnc(claimsBytes)
	signingInput := header + "." + payload
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, vk.Priv, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vAPID t=" + signingInput + "." + b64uEnc(sig) + ", k=" + vk.pubB64(), nil
}

/**
 * RFC 8291 加密一条推送消息（aes128gcm，单记录，rs=4096）。
 * p256dhB64 / authB64 来自浏览器 PushSubscription.toJSON().keys。
 */
func encryptPushPayload(payload []byte, p256dhB64, authB64 string) ([]byte, error) {
	uaPubBytes, err := b64uDec(p256dhB64)
	if err != nil {
		return nil, fmt.Errorf("p256dh 不是有效的 base64url: %w", err)
	}
	authSecret, err := b64uDec(authB64)
	if err != nil {
		return nil, fmt.Errorf("auth 不是有效的 base64url: %w", err)
	}
	if len(uaPubBytes) != 65 || uaPubBytes[0] != 4 {
		return nil, errors.New("p256dh 必须是 65 字节未压缩 P-256 点")
	}
	if len(authSecret) != 16 {
		return nil, errors.New("auth 必须是 16 字节")
	}
	if _, err := ecdh.P256().NewPublicKey(uaPubBytes); err != nil {
		return nil, fmt.Errorf("p256dh 公钥无效: %w", err)
	}

	// 应用服务器临时 ECDH 密钥对与随机盐（每次发送都不同）
	asPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptPushPayloadWith(payload, uaPubBytes, authSecret, asPriv, salt)
}

/** 用指定的应用服务器临时密钥与盐加密（发送用随机值；测试向量用 RFC 8291 附录 A 的固定值） */
func encryptPushPayloadWith(payload, uaPubBytes, authSecret []byte, asPriv *ecdsa.PrivateKey, salt []byte) ([]byte, error) {
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, fmt.Errorf("p256dh 公钥无效: %w", err)
	}
	asPubBytes := elliptic.Marshal(elliptic.P256(), asPriv.X, asPriv.Y)
	asEcdh, err := asPriv.ECDH()
	if err != nil {
		return nil, err
	}
	shared, err := asEcdh.ECDH(uaPub)
	if err != nil {
		return nil, fmt.Errorf("ECDH 失败: %w", err)
	}

	// IKM = HKDF(salt=auth_secret, IKM=ecdh_secret, "WebPush: info" || 0 || ua_public || as_public, 32)
	keyInfo := make([]byte, 0, 14+65+65)
	keyInfo = append(keyInfo, []byte("WebPush: info\x00")...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, keyInfo), ikm); err != nil {
		return nil, err
	}

	// PRK = HKDF-Extract(salt, IKM)；之后 CEK / NONCE 只能做 Expand（不能再 Extract 一次，否则设备端解密失败）
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, err
	}

	// 单记录明文 = payload || 0x02（最后一条记录的分隔符）
	plain := make([]byte, 0, len(payload)+1)
	plain = append(plain, payload...)
	plain = append(plain, 0x02)

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plain, nil)

	// aes128gcm 消息头：salt(16) | rs(4) | idlen(1) | keyid(65) | ciphertext
	const recordSize = 4096
	out := make([]byte, 0, 16+4+1+len(asPubBytes)+len(ct))
	out = append(out, salt...)
	rs := make([]byte, 4)
	binary.BigEndian.PutUint32(rs, recordSize)
	out = append(out, rs...)
	out = append(out, byte(len(asPubBytes)))
	out = append(out, asPubBytes...)
	out = append(out, ct...)
	return out, nil
}

// pushSubscription 是一条 Web Push 订阅（对应 push_subscriptions 表的一行）。
type pushSubscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

type webPushResult struct {
	Status int
	Err    string
	Gone   bool // 404/410：订阅已失效，应删除
}

/** 发送一条 Web Push 消息；payload 为 UTF-8 JSON 或文本（加密传输）。 */
func sendWebPush(client *http.Client, sub pushSubscription, payload []byte, vk *vapidKeys, subject string, ttl int, now time.Time) webPushResult {
	body, err := encryptPushPayload(payload, sub.P256dh, sub.Auth)
	if err != nil {
		return webPushResult{Err: "加密失败: " + err.Error()}
	}
	auth, err := vapidAuthorization(vk, sub.Endpoint, subject, now)
	if err != nil {
		return webPushResult{Err: err.Error()}
	}
	if ttl <= 0 {
		ttl = 86400
	}
	req, err := http.NewRequest(http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return webPushResult{Err: err.Error()}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", fmt.Sprintf("%d", ttl))
	req.Header.Set("Urgency", "normal")
	req.Header.Set("Authorization", auth)
	req.Header.Set("User-Agent", "BoLog-Push/1.0")
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return webPushResult{Err: "网络错误: " + err.Error()}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	res := webPushResult{Status: resp.StatusCode}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return res
	}
	res.Err = fmt.Sprintf("推送服务返回 HTTP %d", resp.StatusCode)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		res.Gone = true
	}
	return res
}
