// capacity.go 是加速卡口径归一化（观测指南 §2「照抄，别自创」+ §3.1 容量结构）。
//
// 口径来源：Jenkins-K8s/Helm-Start-Service-MB.Jenkinsfile
//   - acceleratorSummary（约 2316 行）：键名小写含 gpu/ascend/npu，短名取最后一个 `/` 后段；
//   - 已用/容量：allocated[key] /（physicalCapacity[key] → 回退 capability[key]）；
//   - 份额键 genet.io/share-* 单独展示，绝不并入卡数（红线 #4：1 卡 = 4 份额）。
//
// 硬性要求（§3.1）：解析失败一律 -1，永远不要用 0 表示未知；排序为
// 「物理键在前、份额键在后，然后按 type 字典序」。
package genet

import (
	"sort"
	"strconv"
	"strings"
)

// DeviceCount 是一类设备（含份额键）的三口径 + 两个来源的原始键。
type DeviceCount struct {
	Type      string // 原始键，如 huawei.com/Ascend910
	Short     string // 去前缀，如 Ascend910
	IsShare   bool   // genet.io/share-* 份额键（单独展示，不并卡数）
	Quota     int    // capability，-1 = 未知
	Physical  int    // physicalCapacity，-1 = 未知
	Allocated int    // allocated，-1 = 未知
}

// CapacityOf 是展示口径的"容量"：物理优先于配额（§2.3），都没有则 -1（未知）。
func (d DeviceCount) CapacityOf() int {
	if d.Physical >= 0 {
		return d.Physical
	}
	return d.Quota
}

// IsAcceleratorKey 判断资源键是否加速卡（GPU/NPU）。禁止硬编码 nvidia.com/gpu
// （910B 是 huawei.com/Ascend910；§2.1）。
func IsAcceleratorKey(k string) bool {
	lk := strings.ToLower(k)
	return strings.Contains(lk, "gpu") || strings.Contains(lk, "ascend") || strings.Contains(lk, "npu")
}

// IsShareKey 判断是否 Genet 份额键（虚拟份额，不是卡）：genet.io/share-* 前缀，
// 或任何含 `/share-` 的键（§2.2）。
func IsShareKey(k string) bool {
	lk := strings.ToLower(k)
	return strings.HasPrefix(lk, "genet.io/share-") || strings.Contains(lk, "/share-")
}

// ShortName 去掉资源键的前缀：huawei.com/Ascend910 → Ascend910（Jenkins shortResName）。
func ShortName(k string) string {
	if i := strings.LastIndex(k, "/"); i >= 0 {
		return k[i+1:]
	}
	return k
}

// ParseCount 从 map 里取 key 的数量；缺失/空/非法 → -1（红线 #1：未知 ≠ 0）。
func ParseCount(m map[string]string, key string) int {
	if m == nil {
		return -1
	}
	raw, ok := m[key]
	if !ok {
		return -1
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return -1
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return int(n)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f == float64(int64(f)) {
		return int(int64(f))
	}
	return -1
}

// DevicesFromQueue 从队列的 allocated / physicalCapacity / capability 三张表里
// 汇出加速卡口径（含份额键）。第二个返回值 = "队列是否给了任何加速卡口径"
// （池空 / queue 为 null / 三张表都没有加速卡键 → false）。
func DevicesFromQueue(q *Queue) ([]DeviceCount, bool) {
	if q == nil {
		return nil, false
	}
	keys := map[string]struct{}{}
	for _, m := range []map[string]string{q.Allocated, q.PhysicalCapacity, q.Capability} {
		for k := range m {
			if IsAcceleratorKey(k) {
				keys[k] = struct{}{}
			}
		}
	}
	if len(keys) == 0 {
		return nil, false
	}
	out := make([]DeviceCount, 0, len(keys))
	for k := range keys {
		out = append(out, DeviceCount{
			Type:      k,
			Short:     ShortName(k),
			IsShare:   IsShareKey(k),
			Quota:     ParseCount(q.Capability, k),
			Physical:  ParseCount(q.PhysicalCapacity, k),
			Allocated: ParseCount(q.Allocated, k),
		})
	}
	SortDevices(out)
	return out, true
}

// SortDevices 排序：物理键在前、份额键在后，然后按 type 字典序（§3.1 硬性要求）。
func SortDevices(ds []DeviceCount) {
	sort.SliceStable(ds, func(i, j int) bool {
		if ds[i].IsShare != ds[j].IsShare {
			return !ds[i].IsShare
		}
		return ds[i].Type < ds[j].Type
	})
}
