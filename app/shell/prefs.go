package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

/**
 * 界面偏好（不进入备份，也不影响数据校验）：<dataDir>/prefs.json
 * - window：主窗口上次关闭时的位置与大小
 * - autoBackup：自动备份（开关 / 目录 / 保留份数 / 上次备份时间）
 * - trayDisabled：关闭窗口是否直接退出（false = 留在托盘）
 * - remindBillDays / remindEventDays：周期账单 / 事件提醒的默认提前天数（0–365）
 * - remindPopupDisabled：关闭自绘桌面气泡提醒（false = 开启）
 * - remindItemDisabled / remindBillDisabled：事项提醒 / 周期账单提醒的总开关（false = 开启，默认开启）
 * 开机自启存在注册表 Run 项里，不写 prefs。
 */

type windowRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type autoBackupPref struct {
	Enabled bool   `json:"enabled"`
	Dir     string `json:"dir"`
	Keep    int    `json:"keep"`
	LastAt  int64  `json:"lastAt"`
}

const (
	defaultBillRemindDays  = 7
	defaultEventRemindDays = 1
	maxRemindBeforeDays    = 365
)

type appPrefs struct {
	Window              windowRect     `json:"window"`
	AutoBackup          autoBackupPref `json:"autoBackup"`
	TrayDisabled        bool           `json:"trayDisabled"`
	RemindBillDays      *int           `json:"remindBillDays"`
	RemindEventDays     *int           `json:"remindEventDays"`
	RemindPopupDisabled bool           `json:"remindPopupDisabled"`
	RemindItemDisabled  bool           `json:"remindItemDisabled"`
	RemindBillDisabled  bool           `json:"remindBillDisabled"`
}

type prefsStore struct {
	mu   sync.Mutex
	dir  string
	path string
}

func newPrefsStore(dataDir string) *prefsStore {
	return &prefsStore{
		dir:  dataDir,
		path: filepath.Join(dataDir, "prefs.json"),
	}
}

func (ps *prefsStore) defaultBackupDir() string {
	return filepath.Join(ps.dir, "backups")
}

func (ps *prefsStore) normalize(p *appPrefs) {
	if p.AutoBackup.Dir == "" {
		p.AutoBackup.Dir = ps.defaultBackupDir()
	}
	if p.AutoBackup.Keep < 1 {
		p.AutoBackup.Keep = 7
	}
	if p.AutoBackup.Keep > 50 {
		p.AutoBackup.Keep = 50
	}
	if p.RemindBillDays == nil {
		v := defaultBillRemindDays
		p.RemindBillDays = &v
	} else if *p.RemindBillDays < 0 {
		*p.RemindBillDays = 0
	} else if *p.RemindBillDays > maxRemindBeforeDays {
		*p.RemindBillDays = maxRemindBeforeDays
	}
	if p.RemindEventDays == nil {
		v := defaultEventRemindDays
		p.RemindEventDays = &v
	} else if *p.RemindEventDays < 0 {
		*p.RemindEventDays = 0
	} else if *p.RemindEventDays > maxRemindBeforeDays {
		*p.RemindEventDays = maxRemindBeforeDays
	}
}

func remindBillDays(p appPrefs) int {
	if p.RemindBillDays == nil {
		return defaultBillRemindDays
	}
	return *p.RemindBillDays
}

func remindEventDays(p appPrefs) int {
	if p.RemindEventDays == nil {
		return defaultEventRemindDays
	}
	return *p.RemindEventDays
}

func (ps *prefsStore) loadLocked() appPrefs {
	var p appPrefs
	if b, err := os.ReadFile(ps.path); err == nil {
		_ = json.Unmarshal(b, &p)
	}
	ps.normalize(&p)
	return p
}

func (ps *prefsStore) load() appPrefs {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.loadLocked()
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (ps *prefsStore) saveLocked(p appPrefs) error {
	ps.normalize(&p)
	if err := os.MkdirAll(ps.dir, 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(ps.path, append(b, '\n'), 0644)
}

func (ps *prefsStore) update(fn func(*appPrefs)) (appPrefs, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p := ps.loadLocked()
	fn(&p)
	ps.normalize(&p)
	if err := ps.saveLocked(p); err != nil {
		return p, err
	}
	return p, nil
}
