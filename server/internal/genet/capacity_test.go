package genet

import (
	"testing"
)

// §7.1 表驱动：容量归一化（解析失败一律 -1，永远不要用 0 表示未知）。

// (a) Queue 只有 allocated：physical=-1、quota=-1、allocated=N。
func TestDevicesFromQueue_OnlyAllocated(t *testing.T) {
	q := &Queue{Allocated: QuantityMap{"huawei.com/Ascend910": "8"}}
	ds, known := DevicesFromQueue(q)
	if !known {
		t.Fatalf("known = false，期望 true")
	}
	if len(ds) != 1 {
		t.Fatalf("devices = %+v，期望 1 项", ds)
	}
	d := ds[0]
	if d.Type != "huawei.com/Ascend910" || d.Short != "Ascend910" {
		t.Fatalf("键/短名错误: %+v", d)
	}
	if d.Physical != -1 || d.Quota != -1 {
		t.Fatalf("physical=%d quota=%d，期望都为 -1（缺字段 ≠ 0，红线 #3）", d.Physical, d.Quota)
	}
	if d.Allocated != 8 {
		t.Fatalf("allocated = %d，期望 8", d.Allocated)
	}
}

// (b) physicalCapacity 与 capability 同时存在：CapacityOf() 返回 physical（物理优先于配额，§2.3）。
func TestDevicesFromQueue_PhysicalWinsOverCapability(t *testing.T) {
	q := &Queue{
		Capability:       QuantityMap{"nvidia.com/gpu": "16"},
		PhysicalCapacity: QuantityMap{"nvidia.com/gpu": "8"},
		Allocated:        QuantityMap{"nvidia.com/gpu": "3"},
	}
	ds, known := DevicesFromQueue(q)
	if !known || len(ds) != 1 {
		t.Fatalf("devices = %+v known=%v", ds, known)
	}
	d := ds[0]
	if d.Physical != 8 || d.Quota != 16 {
		t.Fatalf("physical=%d quota=%d，期望 8/16", d.Physical, d.Quota)
	}
	if got := d.CapacityOf(); got != 8 {
		t.Fatalf("CapacityOf() = %d，期望物理 8", got)
	}
}

// (c) 份额键：is_share=true，且不参与物理卡合计（红线 #4：1 卡 = 4 份额，混加放大 4 倍）。
func TestDevicesFromQueue_ShareKeysSeparated(t *testing.T) {
	q := &Queue{
		PhysicalCapacity: QuantityMap{
			"huawei.com/Ascend910":                "8",
			"genet.io/share-huawei.com-Ascend910": "32",
		},
		Allocated: QuantityMap{
			"huawei.com/Ascend910":                "4",
			"genet.io/share-huawei.com-Ascend910": "16",
		},
	}
	ds, known := DevicesFromQueue(q)
	if !known || len(ds) != 2 {
		t.Fatalf("devices = %+v known=%v，期望 2 项（物理 + 份额）", ds, known)
	}
	var physicalTotal int
	shareIdx := -1
	for i, d := range ds {
		if d.IsShare {
			shareIdx = i
			continue
		}
		physicalTotal += d.Physical
	}
	if shareIdx < 0 {
		t.Fatalf("份额键没被识别: %+v", ds)
	}
	if ds[shareIdx].Short != "share-huawei.com-Ascend910" || ds[shareIdx].Physical != 32 {
		t.Fatalf("份额项错误: %+v", ds[shareIdx])
	}
	if physicalTotal != 8 {
		t.Fatalf("物理卡合计 = %d，期望 8（份额 32 不并入，红线 #4）", physicalTotal)
	}
	// 排序：物理键在前、份额键在后（§3.1 硬性要求）。
	if ds[0].IsShare || !ds[1].IsShare {
		t.Fatalf("排序错误（份额应在后）: %+v", ds)
	}
}

// (d) 非法数字 → -1（allocated: "abc"）。
func TestParseCount_InvalidIsNegativeOne(t *testing.T) {
	cases := []struct {
		val  string
		want int
	}{
		{"abc", -1},
		{"", -1},
		{"8x", -1},
		{"8", 8},
		{" 8 ", 8},
		{"8.0", 8},
	}
	for _, c := range cases {
		if got := ParseCount(map[string]string{"k": c.val}, "k"); got != c.want {
			t.Errorf("ParseCount(%q) = %d，期望 %d", c.val, got, c.want)
		}
	}
	if got := ParseCount(nil, "k"); got != -1 {
		t.Errorf("nil map 应得 -1，得到 %d", got)
	}
	if got := ParseCount(map[string]string{"k": "8"}, "missing"); got != -1 {
		t.Errorf("缺 key 应得 -1，得到 %d", got)
	}
}

// (e) 池空 / queue 为 null：known=false（§7.1-e）。加速卡口径缺位时也不得猜 0。
func TestDevicesFromQueue_EmptyPoolOrQueueNull(t *testing.T) {
	if ds, known := DevicesFromQueue(nil); known || ds != nil {
		t.Fatalf("queue=nil 应得 (nil,false)，得到 (%+v,%v)", ds, known)
	}
	q := &Queue{}
	if ds, known := DevicesFromQueue(q); known || ds != nil {
		t.Fatalf("空 queue 应得 (nil,false)，得到 (%+v,%v)", ds, known)
	}
	// 只有 cpu / memory 也不是加速卡口径。
	q = &Queue{Allocated: QuantityMap{"cpu": "16", "memory": "64Gi"}}
	if ds, known := DevicesFromQueue(q); known || ds != nil {
		t.Fatalf("cpu/memory 不算加速卡: (%+v,%v)", ds, known)
	}
}

// 键识别规则（§2.1/§2.2 逐字）。
func TestKeyClassification(t *testing.T) {
	acc := []string{
		"nvidia.com/gpu", "huawei.com/Ascend910", "huawei.com/Ascend910B",
		"volcano.sh/vgpu", "npu.io/card", "GPU", "ASCEND-910",
	}
	for _, k := range acc {
		if !IsAcceleratorKey(k) {
			t.Errorf("IsAcceleratorKey(%q) = false，期望 true", k)
		}
	}
	notAcc := []string{"cpu", "memory", "ephemeral-storage", "genet.io/slots"}
	for _, k := range notAcc {
		if IsAcceleratorKey(k) {
			t.Errorf("IsAcceleratorKey(%q) = true，期望 false", k)
		}
	}
	share := []string{
		"genet.io/share-huawei.com-Ascend910", "genet.io/share-nvidia.com-gpu",
		"foo/share-bar",
	}
	for _, k := range share {
		if !IsShareKey(k) {
			t.Errorf("IsShareKey(%q) = false，期望 true", k)
		}
	}
	if IsShareKey("huawei.com/Ascend910") {
		t.Error("物理键不应被识别为份额键")
	}
	if got := ShortName("huawei.com/Ascend910"); got != "Ascend910" {
		t.Errorf("ShortName = %q，期望 Ascend910", got)
	}
	if got := ShortName("gpu"); got != "gpu" {
		t.Errorf("ShortName(无前缀) = %q，期望 gpu", got)
	}
}
