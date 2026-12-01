package config

// 观测层配置（观测指南 §3.5）：默认值、解析与范围校验（非法值启动报错）。

import (
	"strings"
	"testing"
	"time"
)

func TestLoad_ObserveDefaults(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.ObserveEnabled {
		t.Error("ObserveEnabled 默认应为 true")
	}
	if c.GenetObserveURL != "" || c.GenetObserveAPIKey != "" {
		t.Error("观测 Genet 默认应为空（不复用 runner 的 AG_GENET_BASE_URL）")
	}
	if c.GenetObservePollInterval != 20*time.Second {
		t.Errorf("GenetObservePollInterval = %s，期望 20s", c.GenetObservePollInterval)
	}
	if c.GenetObserveTimeout != 15*time.Second {
		t.Errorf("GenetObserveTimeout = %s，期望 15s", c.GenetObserveTimeout)
	}
	if c.ObserveEventWindow != 30*time.Minute {
		t.Errorf("ObserveEventWindow = %s，期望 30m", c.ObserveEventWindow)
	}
	if c.K8sReserveRatio != 0 {
		t.Errorf("K8sReserveRatio = %v，期望 0", c.K8sReserveRatio)
	}
	if c.K8sObserveNamespaces != nil {
		t.Errorf("未配置时 namespaces 应为 nil（全部），得到 %v", c.K8sObserveNamespaces)
	}
}

func TestLoad_ObserveParsing(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_GENET_URL", "https://genet.dev.huawei.com")
	t.Setenv("AG_GENET_POLL_INTERVAL", "10s")
	t.Setenv("AG_OBSERVE_EVENT_WINDOW", "15m")
	t.Setenv("AG_K8S_OBSERVE_NAMESPACES", "genet-xl, genet-2")
	t.Setenv("AG_K8S_POOL_NODE_SELECTOR", "pool=genet")
	t.Setenv("AG_K8S_RESERVE_RATIO", "0.25")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.GenetObserveURL != "https://genet.dev.huawei.com" {
		t.Errorf("GenetObserveURL = %q", c.GenetObserveURL)
	}
	if c.GenetObservePollInterval != 10*time.Second {
		t.Errorf("poll interval = %s", c.GenetObservePollInterval)
	}
	if c.ObserveEventWindow != 15*time.Minute {
		t.Errorf("event window = %s", c.ObserveEventWindow)
	}
	if len(c.K8sObserveNamespaces) != 2 || c.K8sObserveNamespaces[0] != "genet-xl" || c.K8sObserveNamespaces[1] != "genet-2" {
		t.Errorf("namespaces = %v", c.K8sObserveNamespaces)
	}
	if c.K8sPoolNodeSelector != "pool=genet" {
		t.Errorf("selector = %q", c.K8sPoolNodeSelector)
	}
	if c.K8sReserveRatio != 0.25 {
		t.Errorf("reserve ratio = %v", c.K8sReserveRatio)
	}
	// `*` / all = 全部。
	t.Setenv("AG_K8S_OBSERVE_NAMESPACES", "*")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.K8sObserveNamespaces != nil {
		t.Errorf("`*` 应归一为 nil（全部），得到 %v", c.K8sObserveNamespaces)
	}
}

func TestLoad_ReserveRatioValidation(t *testing.T) {
	clearArgusEnv(t)
	t.Setenv("AG_DB_DSN", "postgres://u:p@localhost:5432/argus")
	t.Setenv("AG_K8S_RESERVE_RATIO", "0.6")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "AG_K8S_RESERVE_RATIO") {
		t.Fatalf("0.6 应启动报错，得到 err=%v", err)
	}
	t.Setenv("AG_K8S_RESERVE_RATIO", "abc")
	if _, err = Load(); err == nil {
		t.Fatal("非数字应启动报错")
	}
	// 边界合法：0 与 0.5。
	t.Setenv("AG_K8S_RESERVE_RATIO", "0.5")
	if _, err = Load(); err != nil {
		t.Fatalf("0.5 应合法: %v", err)
	}
	t.Setenv("AG_K8S_RESERVE_RATIO", "0")
	if _, err = Load(); err != nil {
		t.Fatalf("0 应合法: %v", err)
	}
}
