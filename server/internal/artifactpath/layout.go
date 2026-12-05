// Package artifactpath 统一 Task 产物目录的用户可读布局。
package artifactpath

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
)

var unsafeSegment = regexp.MustCompile(`[^a-z0-9]+`)

// RunnerSegment 把 Task 内唯一的 Runner 执行名映射成安全目录段。
// 原名可读部分保留；短哈希只用于避免大小写/标点归一化后的碰撞，不使用执行序号。
func RunnerSegment(name string) string {
	normalized := strings.ToLower(strings.TrimSpace(name))
	slug := unsafeSegment.ReplaceAllString(normalized, "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 72 {
		slug = strings.Trim(slug[:72], "-")
	}
	if slug == "" {
		slug = "runner"
	}
	sum := sha256.Sum256([]byte(name))
	return slug + "-" + hex.EncodeToString(sum[:])[:6]
}

func RunnerDir(name string) string { return path.Join("runners", RunnerSegment(name)) }
func InputDir(name string) string  { return path.Join("input", RunnerSegment(name)) }
func ExportRef(name string) string { return path.Join("exports", RunnerSegment(name)+".exports.env") }

// NameForLayout 以已落库的 input_ref 判定新旧布局；旧 Task 即使 attempt=1 也绝不改读新目录。
func NameForLayout(attemptNo int, inputRef, name string) string {
	if attemptNo == 1 && strings.HasPrefix(inputRef, "input/") {
		return name
	}
	return ""
}

// LegacyRunnerDir 仅用于读取旧 Task 或旧 attempt 的兼容记录。
func LegacyRunnerDir(attemptNo, seq int) string {
	return path.Join("attempts", itoa(attemptNo), "runners", itoa(seq))
}

// DeployStateRef 是 deploy-state.json 归档副本相对 Task 目录的位置：可读布局落 Task 根目录，
// 旧 attempt 保留 attempts/<n>/。归档端（orchestrator）与读取端（/deploy）共用这一个定义，
// 两边各拼各的就会漂移——漂移过一次，表现是 pods 恒为空。
func DeployStateRef(attemptNo int, artifactName string) string {
	if attemptNo == 1 && artifactName != "" {
		return "deploy-state.json"
	}
	return path.Join("attempts", itoa(attemptNo), "deploy-state.json")
}

func LegacyInputDir(attemptNo, seq int) string {
	return path.Join("attempts", itoa(attemptNo), "input", itoa(seq))
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
