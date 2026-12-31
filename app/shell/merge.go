package main

import (
	"bytes"
	"encoding/json"
)

/**
 * 登录衔接时的客户端合并（本地未登录数据 + 云端数据）。
 * 与服务端 /api/sync 的三方合并同一套规则：按实体 id 合并集合；同一实体两边不同则取 updatedAt 较新的一边并记录冲突。
 * 这里没有共同基线，因此等价于「两边都是新增」：仅一边有的直接保留，两边同 id 才比较更新时间。
 */

func docJsonEq(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}

func docUpdatedAtOf(v any) float64 {
	m, ok := asObject(v)
	if !ok {
		return 0
	}
	n, _ := isFiniteNumber(m["updatedAt"])
	return n
}

func docEntityName(v any) string {
	m, ok := asObject(v)
	if !ok {
		return "?"
	}
	if n, ok := m["name"].(string); ok && n != "" {
		return n
	}
	if t, ok := m["title"].(string); ok && t != "" {
		return t
	}
	if id, ok := m["id"].(string); ok && len(id) > 8 {
		return id[:8]
	}
	return "?"
}

type docMergeSlot struct {
	b, c, l          any
	hasB, hasC, hasL bool
}

func docMergeCollection(baseArr, cloudArr, localArr []any, label string, noUpdatedAtPrefersCloud bool) ([]any, []string) {
	slots := map[string]*docMergeSlot{}
	var order []string
	add := func(arr []any, which byte) {
		for _, raw := range arr {
			obj, ok := asObject(raw)
			if !ok {
				continue
			}
			id, _ := obj["id"].(string)
			if id == "" {
				continue
			}
			sl := slots[id]
			if sl == nil {
				sl = &docMergeSlot{}
				slots[id] = sl
				order = append(order, id)
			}
			switch which {
			case 'b':
				sl.b, sl.hasB = raw, true
			case 'c':
				sl.c, sl.hasC = raw, true
			case 'l':
				sl.l, sl.hasL = raw, true
			}
		}
	}
	add(cloudArr, 'c')
	add(localArr, 'l')
	add(baseArr, 'b')

	out := make([]any, 0, len(order))
	var conflicts []string
	conflict := func(msg string) { conflicts = append(conflicts, msg) }
	resolveBoth := func(a, b any) any {
		if noUpdatedAtPrefersCloud {
			conflict(label + "「" + docEntityName(b) + "」两边都有且不一致，已保留云端版本")
			return b
		}
		if docUpdatedAtOf(a) > docUpdatedAtOf(b) {
			conflict(label + "「" + docEntityName(a) + "」两边都有且不一致，已保留较新的本机版本")
			return a
		}
		conflict(label + "「" + docEntityName(b) + "」两边都有且不一致，已保留较新的云端版本")
		return b
	}

	for _, id := range order {
		sl := slots[id]
		if !sl.hasB {
			switch {
			case sl.hasC && sl.hasL:
				if docJsonEq(sl.c, sl.l) {
					out = append(out, sl.c)
				} else {
					out = append(out, resolveBoth(sl.l, sl.c))
				}
			case sl.hasC:
				out = append(out, sl.c)
			case sl.hasL:
				out = append(out, sl.l)
			}
			continue
		}
		switch {
		case sl.hasC && sl.hasL && docJsonEq(sl.c, sl.l):
			out = append(out, sl.c)
		case sl.hasC && !sl.hasL:
			if docJsonEq(sl.b, sl.c) {
				// 云端未变，本地删除
			} else {
				out = append(out, sl.c)
				conflict(label + "「" + docEntityName(sl.c) + "」本地删除与云端修改冲突，已保留云端")
			}
		case !sl.hasC && sl.hasL:
			if docJsonEq(sl.b, sl.l) {
				// 本地未变，云端删除
			} else {
				out = append(out, sl.l)
				conflict(label + "「" + docEntityName(sl.l) + "」云端删除与本地修改冲突，已保留本地")
			}
		case sl.hasC && sl.hasL:
			if docJsonEq(sl.b, sl.c) {
				out = append(out, sl.l)
			} else if docJsonEq(sl.b, sl.l) {
				out = append(out, sl.c)
			} else {
				out = append(out, resolveBoth(sl.l, sl.c))
			}
		}
	}
	return out, conflicts
}

/** 合并两份文档（无共同基线）：base 传空文档即可得到并集合并结果 */
func docMergeStates(base, cloud, local stateBody) (stateBody, []string) {
	var conflicts []string
	items, c1 := docMergeCollection(base.Items, cloud.Items, local.Items, "事项", false)
	conflicts = append(conflicts, c1...)
	cats, c2 := docMergeCollection(base.Categories, cloud.Categories, local.Categories, "分类", true)
	conflicts = append(conflicts, c2...)
	logs, c3 := docMergeCollection(base.Logs, cloud.Logs, local.Logs, "记录", false)
	conflicts = append(conflicts, c3...)
	anns, c4 := docMergeCollection(base.Anniversaries, cloud.Anniversaries, local.Anniversaries, "日子", false)
	conflicts = append(conflicts, c4...)
	recurring, c5 := docMergeCollection(base.Recurring, cloud.Recurring, local.Recurring, "周期账单", false)
	conflicts = append(conflicts, c5...)
	reminders, c6 := docMergeCollection(base.Reminders, cloud.Reminders, local.Reminders, "提醒", false)
	conflicts = append(conflicts, c6...)
	merged := stateBody{
		SchemaVersion: schemaVersion,
		Items:         nonNil(items),
		Categories:    nonNil(cats),
		Logs:          nonNil(logs),
		Anniversaries: nonNil(anns),
		Recurring:     nonNil(recurring),
		Reminders:     nonNil(reminders),
	}
	return merged, conflicts
}

func docCloneMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func docCloneBody(b stateBody) stateBody {
	raw, _ := json.Marshal(b.toAny())
	var v any
	_ = json.Unmarshal(raw, &v)
	m, _ := asObject(v)
	return stateBodyFromObj(m)
}

/**
 * 登录合并（本机未登录数据 + 云端数据）。在通用并集合并之前先做「同义归一」：
 * - 两端各自的默认分类 id 不同：按「收支方向 + 名称」对齐到云端分类，并把本机记录/周期账单里的 categoryId 改写过去
 * - 两端各自有一个「账单」事项（id 不同）：统一保留云端的账单，把本机账单的流水挂到云端账单下
 * 这样合并结果仍然满足「同类型事项名称唯一 / 分类不重名 / 只有一个账单」的校验规则。
 */
func docMergeLogin(cloud, local stateBody) (stateBody, []string) {
	adj := docCloneBody(local)

	cloudCat := map[string]string{}
	for _, raw := range cloud.Categories {
		if c, ok := asObject(raw); ok {
			kind, _ := c["kind"].(string)
			name, _ := c["name"].(string)
			id, _ := c["id"].(string)
			if kind != "" && name != "" && id != "" {
				cloudCat[kind+"|"+name] = id
			}
		}
	}
	catRemap := map[string]string{}
	keptCats := make([]any, 0, len(adj.Categories))
	for _, raw := range adj.Categories {
		c, ok := asObject(raw)
		if !ok {
			keptCats = append(keptCats, raw)
			continue
		}
		kind, _ := c["kind"].(string)
		name, _ := c["name"].(string)
		id, _ := c["id"].(string)
		if cid, exists := cloudCat[kind+"|"+name]; exists && cid != id {
			catRemap[id] = cid
			continue
		}
		keptCats = append(keptCats, c)
	}
	adj.Categories = keptCats

	cloudLedgerID := ""
	for _, raw := range cloud.Items {
		if it, ok := asObject(raw); ok {
			if typ, _ := it["type"].(string); typ == "money" {
				cloudLedgerID, _ = it["id"].(string)
				break
			}
		}
	}
	ledgerRemap := ""
	keptItems := make([]any, 0, len(adj.Items))
	for _, raw := range adj.Items {
		it, ok := asObject(raw)
		if ok {
			if typ, _ := it["type"].(string); typ == "money" && cloudLedgerID != "" {
				ledgerRemap, _ = it["id"].(string)
				continue
			}
		}
		keptItems = append(keptItems, raw)
	}
	adj.Items = keptItems

	remapLog := func(raw any) any {
		l, ok := asObject(raw)
		if !ok {
			return raw
		}
		l = docCloneMap(l)
		if ledgerRemap != "" {
			if cur, _ := l["itemId"].(string); cur == ledgerRemap {
				l["itemId"] = cloudLedgerID
			}
		}
		if cid, ok := l["categoryId"].(string); ok {
			if nid, found := catRemap[cid]; found {
				l["categoryId"] = nid
			}
		}
		return l
	}
	logs := make([]any, 0, len(adj.Logs))
	for _, raw := range adj.Logs {
		logs = append(logs, remapLog(raw))
	}
	adj.Logs = logs

	recs := make([]any, 0, len(adj.Recurring))
	for _, raw := range adj.Recurring {
		r, ok := asObject(raw)
		if !ok {
			recs = append(recs, raw)
			continue
		}
		r = docCloneMap(r)
		if cid, ok := r["categoryId"].(string); ok {
			if nid, found := catRemap[cid]; found {
				r["categoryId"] = nid
			}
		}
		recs = append(recs, r)
	}
	adj.Recurring = recs

	return docMergeStates(emptySyncBody(), cloud, adj)
}

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
