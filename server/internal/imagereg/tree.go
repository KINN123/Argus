package imagereg

import (
	"sort"
	"strings"
)

// Node 是仓库树的一个节点：namespace（目录，可展开）或 image（叶子）。
// 形状与前端选择器一一对应：叶子带 image（完整仓库名），目录带 children。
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

// treeDir 是构造期的目录节点（dirs 保序去重，leaves 是直属镜像）。
type treeDir struct {
	key    string
	title  string
	order  map[string]*treeDir
	dirs   []*treeDir
	leaves []Node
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
		for i, seg := range segs {
			if prefix == "" {
				prefix = seg
			} else {
				prefix += "/" + seg
			}
			if i == len(segs)-1 {
				cur.leaves = append(cur.leaves, Node{
					Key: prefix, Title: seg, Type: NodeImage, Image: name, IsLeaf: true,
				})
				break
			}
			child, ok := cur.order[seg]
			if !ok {
				child = &treeDir{key: prefix, title: seg, order: map[string]*treeDir{}}
				cur.order[seg] = child
				cur.dirs = append(cur.dirs, child)
			}
			cur = child
		}
	}
	return root.nodes()
}

// nodes 落成值语义输出（目录在前、镜像在后，各自按 key 排序）。
func (d *treeDir) nodes() []Node {
	out := make([]Node, 0, len(d.dirs)+len(d.leaves))
	for _, sub := range d.dirs {
		out = append(out, Node{
			Key: sub.key, Title: sub.title, Type: NodeNamespace, IsLeaf: false, Children: sub.nodes(),
		})
	}
	out = append(out, d.leaves...)
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
