package imagereg

import (
	"sort"
	"strings"
)

// Node 是仓库树的一个节点：namespace（目录，可展开）或 image（仓库，可选择）。
// 形状与前端选择器一一对应：叶子带 image（完整仓库名），目录带 children。
//
// 一个仓库名可能既是可选择的镜像、又是其他仓库路径的前缀（例如
// `ai-dailybuild/ucm-sglang.a2` 与 `ai-dailybuild/ucm-sglang.a2/cache`）。
// 这种节点输出 type=image、带 image，同时带 children（is_leaf=false）——
// 与 Genet 的 Registry 树一致：**前缀仓库不能因为下面还有子仓库就变得不可选**（#299）。
type Node struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Type     string `json:"type"` // namespace | image
	Image    string `json:"image,omitempty"`
	IsLeaf   bool   `json:"is_leaf"`
	Children []Node `json:"children,omitempty"`
}

// NodeType 取值。
const (
	NodeNamespace = "namespace"
	NodeImage     = "image"
)

// treeDir 是构造期的目录节点。image 非空表示该路径本身也是一个仓库；
// dirs 保序（首次出现顺序），输出时统一按 key 排序。
type treeDir struct {
	key   string
	title string
	order map[string]*treeDir
	dirs  []*treeDir
	image string
}

// BuildRepositoryTree 把扁平仓库名（`team/base/cuda`）折成 namespace → image 的树。
// 标签**不**放进树里（标签按 image 懒加载，避免一次请求把 Harbor 拖垮）。
// 输出按 key 稳定排序，前端不做二次排序。
func BuildRepositoryTree(repos []Repository) []Node {
	root := &treeDir{order: map[string]*treeDir{}}
	seen := map[string]bool{}
	for _, repo := range repos {
		name := strings.Trim(strings.TrimSpace(repo.Name), "/")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		segs := make([]string, 0, 4)
		for _, s := range strings.Split(name, "/") {
			if s != "" {
				segs = append(segs, s)
			}
		}
		if len(segs) == 0 {
			continue
		}
		cur := root
		prefix := ""
		for _, seg := range segs {
			if prefix == "" {
				prefix = seg
			} else {
				prefix += "/" + seg
			}
			child, ok := cur.order[seg]
			if !ok {
				child = &treeDir{key: prefix, title: seg, order: map[string]*treeDir{}}
				cur.order[seg] = child
				cur.dirs = append(cur.dirs, child)
			}
			cur = child
		}
		// 走到最后一段：该路径本身是一个仓库（可能同时有子仓库）。
		cur.image = name
	}
	return root.nodes()
}

// nodes 落成值语义输出：每个子节点按“是否有 image”决定 type，按 key 排序。
// image 节点即使有 children 也保持可选择的 type=image（is_leaf=false）。
func (d *treeDir) nodes() []Node {
	out := make([]Node, 0, len(d.dirs))
	for _, sub := range d.dirs {
		n := Node{Key: sub.key, Title: sub.title, IsLeaf: len(sub.dirs) == 0}
		if sub.image != "" {
			n.Type = NodeImage
			n.Image = sub.image
		} else {
			n.Type = NodeNamespace
			n.IsLeaf = false
		}
		if len(sub.dirs) > 0 {
			n.Children = sub.nodes()
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
