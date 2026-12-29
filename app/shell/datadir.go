package main

import (
	"fmt"
	"os"
	"path/filepath"
)

/**
 * 数据目录解析（与旧版一致，优先级）：
 * 1. 环境变量 BOLOG_DATA_DIR（开发 / 测试 / 手动指定）
 * 2. 程序所在目录下的 data（跟着程序走：装在 D:\BoLog 就是 D:\BoLog\data）
 * 3. 安装目录不可写时（例如装在 Program Files）回退到 %APPDATA%\BoLog
 * 从旧版 AppData 位置首次迁移时，复制较新数据到新目录，旧文件保留作备份。
 */

type dataDirInfo struct {
	Dir            string
	Source         string // env | portable | appdata
	MigratedFrom   string
	FallbackReason string
}

func isDirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return false
	}
	probe := filepath.Join(dir, fmt.Sprintf(".write-test-%d", os.Getpid()))
	if err := os.WriteFile(probe, []byte("ok"), 0644); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

func copyIfExists(from, to string) {
	b, err := os.ReadFile(from)
	if err != nil {
		return
	}
	_ = os.WriteFile(to, b, 0644)
}

func appDataDir() string {
	if v := os.Getenv("APPDATA"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "AppData", "Roaming")
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

func resolveDataDir() dataDirInfo {
	if env := os.Getenv("BOLOG_DATA_DIR"); env != "" {
		return dataDirInfo{Dir: env, Source: "env"}
	}

	legacyDir := filepath.Join(appDataDir(), "BoLog")
	localDir := filepath.Join(exeDir(), "data")

	if isDirWritable(localDir) {
		migratedFrom := ""
		localData := filepath.Join(localDir, "data.json")
		legacyData := filepath.Join(legacyDir, "data.json")
		if _, err := os.Stat(localData); os.IsNotExist(err) {
			if _, err2 := os.Stat(legacyData); err2 == nil {
				copyIfExists(legacyData, localData)
				copyIfExists(filepath.Join(legacyDir, "data.bak.json"), filepath.Join(localDir, "data.bak.json"))
				if _, err3 := os.Stat(localData); err3 == nil {
					migratedFrom = legacyDir
				}
			}
		}
		return dataDirInfo{Dir: localDir, Source: "portable", MigratedFrom: migratedFrom}
	}

	return dataDirInfo{
		Dir:            legacyDir,
		Source:         "appdata",
		FallbackReason: "安装目录不可写，数据改存到用户目录",
	}
}
