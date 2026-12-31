package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/hkdf"
)

func TestVAPIDAuthorization(t *testing.T) {
	vk, err := generateVAPIDKeys()
	if err != nil {
		t.Fatalf("generateVAPIDKeys: %v", err)
	}
	// 重新解析一次，验证 base64url 往返
	vk2, err := parseVAPIDKeys(vk.pubB64(), vk.privB64())
	if err != nil {
		t.Fatalf("parseVAPIDKeys: %v", err)
	}
	if vk2.pubB64() != vk.pubB64() {
		t.Fatalf("公钥往返不一致")
	}
	now := time.Now()
	endpoint := "https://web.push.apple.com/abc/def"
	auth, err := vapidAuthorization(vk2, endpoint, "mailto:admin@bobobo.cyou", now)
	if err != nil {
		t.Fatalf("vapidAuthorization: %v", err)
	}
	if !strings.HasPrefix(auth, "vAPID t=") || !strings.Contains(auth, ", k="+vk.pubB64()) {
		t.Fatalf("鉴权头格式不对: %s", auth)
	}
	jwt := strings.TrimPrefix(auth, "vAPID t=")
	jwt = jwt[:strings.Index(jwt, ", k=")]
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 段数不对: %d", len(parts))
	}
	hdrBytes, err := b64uDec(parts[0])
	if err != nil {
		t.Fatalf("header 解码: %v", err)
	}
	var hdr struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "ES256" || hdr.Typ != "JWT" {
		t.Fatalf("header 不对: %s (%v)", hdrBytes, err)
	}
	clBytes, err := b64uDec(parts[1])
	if err != nil {
		t.Fatalf("claims 解码: %v", err)
	}
	var cl vapidClaims
	if err := json.Unmarshal(clBytes, &cl); err != nil {
		t.Fatalf("claims 解析: %v", err)
	}
	if cl.Aud != "https://web.push.apple.com" {
		t.Fatalf("aud 不对: %q", cl.Aud)
	}
	if cl.Sub != "mailto:admin@bobobo.cyou" {
		t.Fatalf("sub 不对: %q", cl.Sub)
	}
	if cl.Exp <= now.Unix() || cl.Exp > now.Add(13*time.Hour).Unix() {
		t.Fatalf("exp 不合理: %d", cl.Exp)
	}
	sig, err := b64uDec(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("签名解码失败或长度不为 64: %v len=%d", err, len(sig))
	}
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&vk2.Priv.PublicKey, digest[:], r, s) {
		t.Fatalf("ES256 签名校验失败")
	}
}

// 解密 RFC 8291 消息（模拟浏览器端的解密过程），验证 encryptPushPayload 的输出可被恢复。
func decryptPushPayloadForTest(body []byte, uaPriv *ecdh.PrivateKey, uaPubBytes, authSecret []byte) ([]byte, error) {
	if len(body) < 16+4+1+65+16 {
		return nil, io.ErrUnexpectedEOF
	}
	salt := body[:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	if rs != 4096 {
		return nil, io.ErrShortBuffer
	}
	idLen := int(body[20])
	if idLen != 65 {
		return nil, io.ErrShortBuffer
	}
	asPubBytes := body[21 : 21+idLen]
	ct := body[21+idLen:]
	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		return nil, err
	}
	shared, err := uaPriv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	keyInfo := append([]byte("WebPush: info\x00"), uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, keyInfo), ikm); err != nil {
		return nil, err
	}
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, io.ErrUnexpectedEOF
	}
	return plain[:len(plain)-1], nil
}

func TestEncryptPushPayloadRoundtrip(t *testing.T) {
	// 模拟浏览器端
	uaKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ua key: %v", err)
	}
	uaPub := uaKey.PublicKey().Bytes()
	authSecret := make([]byte, 16)
	if _, err := rand.Read(authSecret); err != nil {
		t.Fatalf("auth: %v", err)
	}
	for _, payload := range [][]byte{
		[]byte(`{"title":"BoLog 提醒","body":"今天有 1 项待办"}`),
		[]byte("x"),
	} {
		body, err := encryptPushPayload(payload, b64uEnc(uaPub), b64uEnc(authSecret))
		if err != nil {
			t.Fatalf("encrypt: %v", err)
		}
		got, err := decryptPushPayloadForTest(body, uaKey, uaPub, authSecret)
		if err != nil {
			t.Fatalf("decrypt: %v", err)
		}
		if string(got) != string(payload) {
			t.Fatalf("解密内容不一致: got %q want %q", got, payload)
		}
	}
	// 非法输入
	if _, err := encryptPushPayload([]byte("x"), "bad", b64uEnc(authSecret)); err == nil {
		t.Fatalf("非法 p256dh 应报错")
	}
	shortAuth := make([]byte, 8)
	if _, err := encryptPushPayload([]byte("x"), b64uEnc(uaPub), b64uEnc(shortAuth)); err == nil {
		t.Fatalf("非法 auth 长度应报错")
	}
}

// RFC 8291 附录 A 官方测试向量：确保密钥派生/加密与标准完全一致（之前用错 HKDF 导致设备端解密失败）
func TestRFC8291Vector(t *testing.T) {
	asPrivRaw, err := b64uDec("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	if err != nil {
		t.Fatalf("as_private: %v", err)
	}
	x, y := elliptic.P256().ScalarBaseMult(asPrivRaw)
	asPriv := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, D: new(big.Int).SetBytes(asPrivRaw)}
	const wantAsPub = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	if got := b64uEnc(elliptic.Marshal(elliptic.P256(), x, y)); got != wantAsPub {
		t.Fatalf("测试向量 as_public 推导不一致: %s", got)
	}
	uaPub, err := b64uDec("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	if err != nil {
		t.Fatalf("ua_public: %v", err)
	}
	authSecret, _ := b64uDec("BTBZMqHH6r4Tts7J_aSIgg")
	salt, _ := b64uDec("DGv6ra1nlYgDCS1FRnbzlw")
	plaintext := []byte("When I grow up, I want to be a watermelon")
	got, err := encryptPushPayloadWith(plaintext, uaPub, authSecret, asPriv, salt)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	const wantBody = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64uEnc(got) != wantBody {
		t.Fatalf("与 RFC 8291 测试向量不一致\n got: %s\nwant: %s", b64uEnc(got), wantBody)
	}
}

func TestSendWebPush(t *testing.T) {
	uaKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ua key: %v", err)
	}
	uaPub := uaKey.PublicKey().Bytes()
	authSecret := make([]byte, 16)
	_, _ = rand.Read(authSecret)
	payload := []byte(`{"title":"BoLog 提醒","body":"测试通知"}`)

	var gotAuth, gotEnc, gotTTL string
	var gotBody []byte
	status := http.StatusCreated
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotEnc = r.Header.Get("Content-Encoding")
		gotTTL = r.Header.Get("TTL")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	vk, _ := generateVAPIDKeys()
	sub := pushSubscription{Endpoint: srv.URL + "/push/abc", P256dh: b64uEnc(uaPub), Auth: b64uEnc(authSecret)}
	res := sendWebPush(srv.Client(), sub, payload, vk, "mailto:admin@bobobo.cyou", 3600, time.Now())
	if res.Err != "" || res.Gone || res.Status != http.StatusCreated {
		t.Fatalf("sendWebPush 失败: %+v", res)
	}
	if !strings.HasPrefix(gotAuth, "vAPID t=") || gotEnc != "aes128gcm" || gotTTL != "3600" {
		t.Fatalf("请求头不对: auth=%q enc=%q ttl=%q", gotAuth, gotEnc, gotTTL)
	}
	plain, err := decryptPushPayloadForTest(gotBody, uaKey, uaPub, authSecret)
	if err != nil || string(plain) != string(payload) {
		t.Fatalf("请求体解密不一致: %q err=%v", plain, err)
	}

	// 410 Gone → 标记删除
	status = http.StatusGone
	res = sendWebPush(srv.Client(), sub, payload, vk, "mailto:admin@bobobo.cyou", 3600, time.Now())
	if !res.Gone || res.Status != http.StatusGone {
		t.Fatalf("410 应标记 Gone: %+v", res)
	}
	// 非 HTTPS 端点应被拒
	res = sendWebPush(srv.Client(), pushSubscription{Endpoint: "http://insecure.example/x", P256dh: sub.P256dh, Auth: sub.Auth}, payload, vk, "mailto:admin@bobobo.cyou", 3600, time.Now())
	if res.Err == "" || res.Gone {
		t.Fatalf("非 HTTPS 应失败: %+v", res)
	}
}
