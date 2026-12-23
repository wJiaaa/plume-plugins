// lineage.go 实现画廊衍生谱系单列深度优先拓扑排序、祖先路径高亮、无重叠左侧槽道分配
// 与连通分量家族规模兜底计算（完整对齐旧版 gallery_lineage.go 算法）。
package gallery

import (
	"cmp"
	"slices"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// LineageTree 描述单个连通家族经拓扑排布后的有序成员、节点属性、向下连线与槽道总数。
type LineageTree struct {
	Order []GalleryItem
	Nodes []LineageNodeLayout
	Links []LineageLinkLayout
	Lanes int
}

// BuildLineageTree 按深度优先拓扑顺序排列家族成员（多父合流等待全部父节点出现以确保所有连线严格向下），
// 标记当前节点的祖先路径并贪心分配互不重叠的左侧槽道。
func BuildLineageTree(
	family []GalleryItem,
	edges []pluginapi.MediaLineageEdge,
	currentID string,
) LineageTree {
	if len(family) == 0 {
		return LineageTree{}
	}

	members := make(map[string]GalleryItem, len(family))
	for _, item := range family {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = strings.TrimSpace(item.ObjectID)
		}
		if id == "" {
			continue
		}
		item.ID = id
		if item.ObjectID == "" {
			item.ObjectID = id
		}
		members[id] = item
	}
	if len(members) == 0 {
		return LineageTree{}
	}

	rawParents := make(map[string][]string, len(members))
	annotationChild := make(map[string]bool)
	addParent := func(childID, parentID string) {
		if childID == "" || parentID == "" || childID == parentID {
			return
		}
		if _, ok := members[childID]; !ok {
			return
		}
		if _, ok := members[parentID]; !ok {
			return
		}
		if slices.Contains(rawParents[childID], parentID) {
			return
		}
		rawParents[childID] = append(rawParents[childID], parentID)
	}

	for _, edge := range edges {
		pID := strings.TrimSpace(edge.ParentID)
		cID := strings.TrimSpace(edge.ChildID)
		addParent(cID, pID)
		rel := strings.ToLower(strings.TrimSpace(edge.Relation))
		if rel == "annotate" {
			annotationChild[cID] = true
		}
	}
	for _, item := range members {
		for _, pID := range item.ParentIDs {
			addParent(item.ID, strings.TrimSpace(pID))
		}
	}

	children := make(map[string][]GalleryItem, len(members))
	sortedFamily := make([]GalleryItem, 0, len(members))
	for id, item := range members {
		sortedFamily = append(sortedFamily, item)
		for _, pID := range rawParents[id] {
			children[pID] = append(children[pID], item)
		}
	}
	for pID := range children {
		slices.SortFunc(children[pID], compareItemEarliest)
	}
	slices.SortFunc(sortedFamily, compareItemEarliest)

	order := make([]GalleryItem, 0, len(sortedFamily))
	seen := make(map[string]bool, len(sortedFamily))
	visit := func(start GalleryItem) {
		// 使用显式栈防止深链路递归爆栈，逆序压入已就绪子节点使最早分支先展开。
		stack := []GalleryItem{start}
		for len(stack) > 0 {
			node := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[node.ID] {
				continue
			}
			seen[node.ID] = true
			order = append(order, node)

			var ready []GalleryItem
			for _, child := range children[node.ID] {
				if seen[child.ID] {
					continue
				}
				allReady := true
				for _, pID := range rawParents[child.ID] {
					if !seen[pID] {
						allReady = false
						break
					}
				}
				if allReady {
					ready = append(ready, child)
				}
			}
			for i := len(ready) - 1; i >= 0; i-- {
				stack = append(stack, ready[i])
			}
		}
	}

	for _, node := range sortedFamily {
		if len(rawParents[node.ID]) == 0 {
			visit(node)
		}
	}
	// 极端异常环兜底：确保全部家族节点都会被列出而不丢失。
	for _, node := range sortedFamily {
		visit(node)
	}

	rowIdx := make(map[string]int, len(order))
	nodes := make([]LineageNodeLayout, 0, len(order))
	for i, item := range order {
		rowIdx[item.ID] = i
		parents := append([]string(nil), rawParents[item.ID]...)
		kind := strings.ToLower(strings.TrimSpace(item.Kind))
		isAnnot := annotationChild[item.ID] || kind == KindAnnotated
		isRef := !isAnnot && kind == KindReference
		nodes = append(nodes, LineageNodeLayout{
			ID:           item.ID,
			Row:          i,
			Parents:      parents,
			IsAnnotation: isAnnot,
			IsReference:  isRef,
		})
	}

	targetID := strings.TrimSpace(currentID)
	onPath := make(map[string]bool)
	climb := []string{targetID}
	for len(climb) > 0 {
		id := climb[len(climb)-1]
		climb = climb[:len(climb)-1]
		if onPath[id] {
			continue
		}
		if _, ok := members[id]; !ok {
			continue
		}
		onPath[id] = true
		climb = append(climb, rawParents[id]...)
	}

	links := make([]LineageLinkLayout, 0)
	for _, item := range order {
		for _, pID := range rawParents[item.ID] {
			from, to := rowIdx[pID], rowIdx[item.ID]
			if from > to {
				from, to = to, from
			}
			links = append(links, LineageLinkLayout{
				From:   from,
				To:     to,
				Lane:   -1,
				OnPath: onPath[pID] && onPath[item.ID],
			})
		}
	}

	type span struct{ from, to int }
	var taken [][]span
	bentIdx := make([]int, 0, len(links))
	for i, link := range links {
		if link.To != link.From+1 {
			bentIdx = append(bentIdx, i)
		}
	}
	slices.SortFunc(bentIdx, func(a, b int) int {
		la, lb := links[a], links[b]
		if la.From != lb.From {
			return cmp.Compare(la.From, lb.From)
		}
		return cmp.Compare(la.To, lb.To)
	})

	for _, idx := range bentIdx {
		link := links[idx]
		lane := -1
		for l, spans := range taken {
			free := true
			for _, sp := range spans {
				if !(sp.to < link.From || sp.from > link.To) {
					free = false
					break
				}
			}
			if free {
				lane = l
				break
			}
		}
		if lane == -1 {
			lane = len(taken)
			taken = append(taken, nil)
		}
		taken[lane] = append(taken[lane], span{from: link.From, to: link.To})
		links[idx].Lane = lane
	}

	return LineageTree{
		Order: order,
		Nodes: nodes,
		Links: links,
		Lanes: len(taken),
	}
}

// ComputeFamilySizes 计算一批资产的连通分量家族规模；优先沿用后端给出的正整数 FamilySize，
// 缺失时基于 ParentIDs 与 ChildIDs 邻接关系兜底计算，确保每项至少为 1。
func ComputeFamilySizes(items []pluginapi.MediaAssetItem) map[string]int {
	adj := make(map[string][]string, len(items))
	known := make(map[string]bool, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ObjectID)
		if id == "" {
			continue
		}
		known[id] = true
		for _, p := range it.ParentIDs {
			pid := strings.TrimSpace(p)
			if pid != "" && pid != id {
				adj[id] = append(adj[id], pid)
				adj[pid] = append(adj[pid], id)
			}
		}
		for _, c := range it.ChildIDs {
			cid := strings.TrimSpace(c)
			if cid != "" && cid != id {
				adj[id] = append(adj[id], cid)
				adj[cid] = append(adj[cid], id)
			}
		}
	}

	computed := make(map[string]int, len(known))
	for id := range known {
		if _, done := computed[id]; done {
			continue
		}
		visited := map[string]bool{id: true}
		stack := []string{id}
		var comp []string
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp = append(comp, cur)
			for _, next := range adj[cur] {
				if !visited[next] {
					visited[next] = true
					stack = append(stack, next)
				}
			}
		}
		for _, member := range comp {
			computed[member] = len(comp)
		}
	}

	sizes := make(map[string]int, len(items))
	for _, it := range items {
		id := strings.TrimSpace(it.ObjectID)
		if id == "" {
			continue
		}
		if it.FamilySize > 0 {
			sizes[id] = it.FamilySize
			continue
		}
		if sz := computed[id]; sz > 0 {
			sizes[id] = sz
		} else {
			sizes[id] = 1
		}
	}
	return sizes
}

func compareItemEarliest(a, b GalleryItem) int {
	if a.CreatedAtUnix != b.CreatedAtUnix {
		return cmp.Compare(a.CreatedAtUnix, b.CreatedAtUnix)
	}
	if a.BatchIndex != b.BatchIndex {
		return cmp.Compare(a.BatchIndex, b.BatchIndex)
	}
	return cmp.Compare(a.ID, b.ID)
}

func resolveOpenSessionID(root GalleryItem, family []GalleryItem, edges []pluginapi.MediaLineageEdge) string {
	if sid := strings.TrimSpace(root.SessionID); sid != "" {
		return sid
	}
	byID := make(map[string]GalleryItem, len(family))
	for _, member := range family {
		byID[member.ID] = member
	}
	var best GalleryItem
	found := false
	consider := func(cand GalleryItem) {
		if strings.TrimSpace(cand.SessionID) == "" {
			return
		}
		if !isGeneratedKind(cand.Kind) {
			return
		}
		if !found || compareItemEarliest(cand, best) < 0 {
			best = cand
			found = true
		}
	}
	for _, edge := range edges {
		if edge.ParentID == root.ID {
			if child, ok := byID[edge.ChildID]; ok {
				consider(child)
			}
		}
	}
	for _, childID := range root.ChildIDs {
		if child, ok := byID[childID]; ok {
			consider(child)
		}
	}
	if found {
		return strings.TrimSpace(best.SessionID)
	}
	for _, member := range family {
		if sid := strings.TrimSpace(member.SessionID); sid != "" {
			return sid
		}
	}
	return ""
}

func isGeneratedKind(kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	return k == "" || k == KindGenerated
}
