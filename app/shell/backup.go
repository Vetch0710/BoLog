package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

/**
 * 自动备份（v1.1）
 * - 文件格式与手动导出相同（bolog-backup v1），可直接用「导入恢复」读回
 * - 启动后若距上次备份 ≥ 24 小时补一次；运行期间每 5 分钟检查；退出时也会备份一次
 * - 目录内只保留最近 N 份 BoLog-auto-*.json（默认 N=7）
 */

const autoBackupIntervalMs = int64(24 * 60 * 60 * 1000)
const autoBackupPrefix = "BoLog-auto-"

var autoBackupMu sync.Mutex

/** 从当前 data.json 生成一份 bolog-backup 到指定目录，返回文件路径 */
func makeAutoBackup(st *Storage, dir string, keep int) (string, error) {
	autoBackupMu.Lock()
	defer autoBackupMu.Unlock()

	raw, err := os.ReadFile(st.dataFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", errors.New("还没有可备份的数据")
		}
		return "", fmt.Errorf("读取数据失败：%v", err)
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", errors.New("当前数据文件无法解析")
	}
	obj, ok := asObject(parsed)
	if !ok || obj["format"] != dataFormat {
		return "", errors.New("当前数据文件格式异常")
	}
	body := normalizeState(obj)
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		return "", fmt.Errorf("当前数据未通过校验：%v", err)
	}
	if dir == "" {
		dir = filepath.Join(st.dataDir, "backups")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("无法创建备份文件夹：%v", err)
	}
	now := time.Now()
	doc := backupDoc{
		Format:     backupFormat,
		Version:    backupVersion,
		ExportedAt: now.UTC().Format("2006-01-02T15:04:05.000Z"),
		Data:       body,
	}
	base := autoBackupPrefix + now.Format("20060102-150405.000")
	out := filepath.Join(dir, base+".json")
	for i := 1; ; i++ {
		if _, err := os.Stat(out); errors.Is(err, os.ErrNotExist) {
			break
		}
		out = filepath.Join(dir, fmt.Sprintf("%s-%d.json", base, i))
	}
	if err := writeFileAtomic(out, []byte(marshalPretty(doc)), 0644); err != nil {
		return "", fmt.Errorf("写入备份失败：%v", err)
	}
	if keep < 1 {
		keep = 1
	}
	pruneAutoBackups(dir, keep)
	return out, nil
}

func pruneAutoBackups(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type fileItem struct {
		name string
		mod  time.Time
	}
	var items []fileItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if !strings.HasPrefix(n, autoBackupPrefix) || !strings.HasSuffix(n, ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, fileItem{name: n, mod: info.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].mod.Equal(items[j].mod) {
			return items[i].mod.After(items[j].mod)
		}
		return items[i].name > items[j].name
	})
	for i := keep; i < len(items); i++ {
		_ = os.Remove(filepath.Join(dir, items[i].name))
	}
}

/** 按需自动备份（调度用）：返回本次是否真的备份了 */
func runAutoBackupIfDue(st *Storage, ps *prefsStore) {
	p := ps.load()
	if !p.AutoBackup.Enabled {
		return
	}
	if p.AutoBackup.LastAt > 0 && nowMs()-p.AutoBackup.LastAt < autoBackupIntervalMs {
		return
	}
	if _, err := os.Stat(st.dataFile); err != nil {
		return
	}
	path, err := makeAutoBackup(st, p.AutoBackup.Dir, p.AutoBackup.Keep)
	if err != nil {
		debugLog("auto backup failed: %v", err)
		return
	}
	debugLog("auto backup ok: %s", path)
	_, _ = ps.update(func(q *appPrefs) { q.AutoBackup.LastAt = nowMs() })
}

func startAutoBackupLoop(st *Storage, ps *prefsStore, stop <-chan struct{}) {
	go func() {
		time.Sleep(3 * time.Second)
		runAutoBackupIfDue(st, ps)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				runAutoBackupIfDue(st, ps)
			}
		}
	}()
}

/** 退出时的自动备份（无论今天是否已备份过，只要开启就再留一份） */
func runAutoBackupOnExit(st *Storage, ps *prefsStore) {
	p := ps.load()
	if !p.AutoBackup.Enabled {
		return
	}
	if _, err := os.Stat(st.dataFile); err != nil {
		return
	}
	path, err := makeAutoBackup(st, p.AutoBackup.Dir, p.AutoBackup.Keep)
	if err != nil {
		debugLog("exit auto backup failed: %v", err)
		return
	}
	debugLog("exit auto backup ok: %s", path)
	_, _ = ps.update(func(q *appPrefs) { q.AutoBackup.LastAt = nowMs() })
}
