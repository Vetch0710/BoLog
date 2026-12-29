package main

import (
	"os"
	"strings"

	"golang.org/x/sys/windows/registry"
)

/** 开机自启：HKCU\Software\Microsoft\Windows\CurrentVersion\Run 下的 BoLog 值 */
const (
	runRegPath  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValue = "BoLog"
)

func autoStartTarget() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return `"` + exe + `"`, nil
}

func autoStartEnabled() bool {
	target, err := autoStartTarget()
	if err != nil {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(runRegValue)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(val), target)
}

func setAutoStart(enabled bool) (bool, error) {
	if enabled {
		target, err := autoStartTarget()
		if err != nil {
			return false, err
		}
		k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE)
		if err != nil {
			return false, err
		}
		defer k.Close()
		if err := k.SetStringValue(runRegValue, target); err != nil {
			return false, err
		}
		return autoStartEnabled(), nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE)
	if err != nil {
		return false, nil
	}
	defer k.Close()
	if err := k.DeleteValue(runRegValue); err != nil && err != registry.ErrNotExist {
		return autoStartEnabled(), err
	}
	return autoStartEnabled(), nil
}
