package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (b *Bridge) restoreProxyPort() error {
	if b.proxyFile == "" {
		return nil
	}
	data, err := os.ReadFile(b.proxyFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("无法读取本地代理设置：%w", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return fmt.Errorf("保存的本地代理端口无效，请重新填写")
	}
	if port == 0 {
		return nil
	}
	settings := b.hub.Settings()
	settings.ProxyPort = port
	return b.hub.SetSettings(settings)
}

func saveProxyPort(path string, port int) error {
	err := writePreference(path, strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("代理端口已在本次运行生效，但无法保存供下次启动使用：%w", err)
	}
	return nil
}

func writePreference(path, value string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "preference-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := fmt.Fprintln(file, value)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (b *Bridge) restoreVLANNoiseFilter() error {
	if b.proxyFile == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(b.proxyFile), "vlan-noise-filter"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("无法读取虚拟局域网降噪设置：%w", err)
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(string(data)))
	if err != nil {
		return fmt.Errorf("保存的虚拟局域网降噪设置无效，请重新设置")
	}
	b.hub.SetVLANNoiseFilter(enabled)
	return nil
}

func (b *Bridge) saveVLANNoiseFilter(enabled bool) error {
	if b.proxyFile == "" {
		return nil
	}
	if err := writePreference(filepath.Join(filepath.Dir(b.proxyFile), "vlan-noise-filter"), strconv.FormatBool(enabled)); err != nil {
		return fmt.Errorf("降噪设置已生效，但无法保存供下次启动使用：%w", err)
	}
	return nil
}

// Store user choices only; STUN defaults and room credentials are never restored from disk.
type networkPreference struct {
	SignalDomain  string `json:"signalDomain"`
	Strategy      string `json:"strategy"`
	VLAN          bool   `json:"vlan"`
	IPv4Only      bool   `json:"ipv4Only"`
	ICEPort       int    `json:"icePort"`
	TCPPublicIPv4 string `json:"tcpPublicIpv4,omitempty"`
}

func (b *Bridge) saveNetwork() error {
	if b.proxyFile == "" {
		return nil
	}
	s := b.hub.Settings()
	data, err := json.Marshal(networkPreference{s.SignalDomain, s.Strategy, s.VLAN, s.IPv4Only, s.ICEPort, s.TCPPublicIPv4})
	if err != nil {
		return err
	}
	return writePreference(filepath.Join(filepath.Dir(b.proxyFile), "network.json"), string(data))
}
func (b *Bridge) restoreNetwork() error {
	if b.proxyFile == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(b.proxyFile), "network.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var v networkPreference
	if err = json.Unmarshal(data, &v); err != nil {
		return err
	}
	s := b.hub.Settings()
	s.SignalDomain, s.Strategy, s.VLAN, s.IPv4Only, s.ICEPort, s.TCPPublicIPv4 = v.SignalDomain, v.Strategy, v.VLAN, v.IPv4Only, v.ICEPort, v.TCPPublicIPv4
	return b.hub.SetSettings(s)
}
