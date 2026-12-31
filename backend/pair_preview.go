// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
)

type previewQuery struct {
	Target   string `json:"target"`
	Actor    string `json:"actor,omitempty"`
	Page     int    `json:"page,omitempty"`
	Size     int    `json:"size,omitempty"`
	Category string `json:"category,omitempty"`
	Action   string `json:"action,omitempty"`
	Query    string `json:"query,omitempty"`
	Token    string `json:"token,omitempty"`
}
type pairPage struct {
	pairTask
	Schema     int               `json:"schema"`
	CanForce   bool              `json:"can_force"`
	CanSwitch  bool              `json:"can_switch"`
	Reason     string            `json:"reason"`
	Counts     map[string]any    `json:"counts"`
	DNS        map[string]uint64 `json:"dns_revisions"`
	Nodes      []pairStatus      `json:"nodes"`
	Categories []string          `json:"categories"`
	Changes    []model.Change    `json:"changes"`
	Total      int               `json:"total"`
	Expires    int64             `json:"expires"`
}
type pairPreview struct {
	data  pairPage
	actor string
}
type pairStateView struct {
	FreeBytes *uint64     `json:"free_bytes,omitempty"`
	Node      pairStatus  `json:"node"`
	State     model.State `json:"state"`
}

func (b *Backend) pairView() pairStateView {
	var budget *uint64
	if _, v, e := haDiskCapacity(b.Config.DataDir); e == nil {
		budget = &v
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	return pairStateView{Node: b.pairStatusLocked(), State: *b.Store.State.Load(), FreeBytes: budget}
}
func (b *Backend) pairState(w http.ResponseWriter, r *http.Request) {
	platform.JSON(w, 200, b.pairView())
}

func (b *Backend) pairSwitchEligibility(x, y pairStatus) (bool, bool, string) {
	if !b.validPeer(y) || x.Schema < 2 || y.Schema < 2 {
		return false, false, "需先核对集群归属并将两个节点升级到支持交接保护的版本"
	}
	if !x.Connected || !y.Connected || x.ProbeError != "" || y.ProbeError != "" {
		return false, false, "双方须完成正常双向探测"
	}
	if x.Unhealthy || y.Unhealthy {
		return false, false, "节点存储异常，请先恢复存储"
	}
	if x.busy() || y.busy() {
		return false, false, "请先核对并处理现有交接任务"
	}
	if x.Revision == y.Revision && (x.Hash != y.Hash || x.ReceiptHash != y.ReceiptHash) || x.Diverged || y.Diverged || x.Generation != y.Generation || x.Primary != y.Primary {
		return false, true, "版本、角色或操作历史分叉，必须明确指定保留方"
	}
	if x.Revision != y.Revision {
		if x.Primary == x.Name && x.Sync == "conflict" || y.Primary == y.Name && y.Sync == "conflict" {
			return false, true, "没有可核实的共同历史，必须明确指定保留方"
		}
		return false, false, "正在追平数据或复制受阻，请先核对复制状态"
	}
	return true, false, ""
}
func (b *Backend) buildPreview(ctx context.Context, query previewQuery) (pairPage, error) {
	if !b.pair.previewBusy.CompareAndSwap(false, true) {
		return pairPage{}, errors.New("正在计算其他交接差异，请稍后重试")
	}
	defer b.pair.previewBusy.Store(false)
	x := b.pairView()
	var y pairStateView
	if err := b.pairCall(ctx, "GET", "/api/ha/state", nil, &y); err != nil {
		return pairPage{}, errors.New("需双方在线且支持新交接协议才能预览")
	}
	if !b.validPeer(y.Node) || model.Hash(y.State) != y.Node.Hash || y.State.Revision != y.Node.Revision {
		return pairPage{}, errPairChanged
	}
	ok, force, reason := b.pairSwitchEligibility(x.Node, y.Node)
	target, recipient := x, y
	if query.Target == y.Node.Name {
		target, recipient = y, x
	}
	body, err := json.Marshal(target.State)
	if err != nil {
		return pairPage{}, err
	}
	for _, v := range []pairStateView{x, y} {
		if v.FreeBytes != nil && *v.FreeBytes < uint64(len(body))*3 {
			ok = false
			force = false
			reason = "节点 " + v.Node.Name + " 剩余空间不足，不能准备交接"
		}
	}
	merged := target.State
	merged.Revision = max(x.State.Revision, y.State.Revision) + 1
	merged.DNSRevision = max(x.State.DNSRevision, y.State.DNSRevision) + 1
	if merged.Revision == 0 || merged.DNSRevision == 0 {
		return pairPage{}, errors.New("版本已达上限")
	}
	t := pairTask{Target: query.Target, Token: rand.Text(), Generation: max(x.Node.Generation, y.Node.Generation) + 1,
		Expected: map[string]string{x.Node.Name: x.Node.Hash, y.Node.Name: y.Node.Hash},
		Force:    force, Revision: merged.Revision, DNSRevision: merged.DNSRevision, ResultHash: model.Hash(merged), ReceiptHash: target.Node.ReceiptHash}
	page := pairPage{pairTask: t, Schema: 2, CanSwitch: ok, CanForce: force, Reason: reason, Nodes: []pairStatus{x.Node, y.Node},
		Counts:  map[string]any{x.Node.Name: nodeCounts(x.State), y.Node.Name: nodeCounts(y.State)},
		DNS:     map[string]uint64{x.Node.Name: x.State.DNSRevision, y.Node.Name: y.State.DNSRevision},
		Expires: time.Now().Add(2 * time.Minute).Unix(), Categories: []string{}}
	if x.Node.Hash != y.Node.Hash {
		page.Changes = model.Diff(recipient.State, target.State)
	}
	for _, r := range page.Changes {
		if !slices.Contains(page.Categories, r.Kind) {
			page.Categories = append(page.Categories, r.Kind)
		}
	}
	slices.Sort(page.Categories)
	p := b.pair
	p.previewMu.Lock()
	defer p.previewMu.Unlock()
	var oldest string
	for id, pre := range p.previews {
		if pre.data.Expires <= time.Now().Unix() {
			delete(p.previews, id)
			continue
		}
		if oldest == "" || pre.data.Expires < p.previews[oldest].data.Expires {
			oldest = id
		}
	}
	if len(p.previews) >= 4 {
		delete(p.previews, oldest)
	}
	p.previews[t.Token] = &pairPreview{data: page, actor: query.Actor}
	return page, nil
}
func (p *pairRuntime) preview(token, actor string) (pairPage, error) {
	p.previewMu.Lock()
	defer p.previewMu.Unlock()
	v := p.previews[token]
	if v == nil || v.actor != "" && v.actor != actor || time.Now().Unix() >= v.data.Expires {
		return pairPage{}, errors.New("预览已失效或操作者已变化，请重新预览")
	}
	return v.data, nil
}

// model.Diff 的 map 条目可能含装箱后的 nil RawMessage，按线格式判断增删。
func emptySide(v any) bool {
	if v == nil {
		return true
	}
	raw, ok := v.(json.RawMessage)
	return ok && (len(raw) == 0 || string(raw) == "null")
}

func (b *Backend) previewPairSwitch(w http.ResponseWriter, r *http.Request) {
	var q previewQuery
	if err := platform.Decode(w, r, &q); err != nil {
		platform.Error(w, 400, err)
		return
	}
	if q.Target != b.Config.Name && q.Target != b.pair.peer.ID || q.Page < 0 || q.Page > 10000000 || q.Size < 0 || q.Size > 200 || len(q.Query) > 512 || len(q.Actor) > 256 || !slices.Contains([]string{"", "change", "add", "remove"}, q.Action) {
		platform.Error(w, 400, errors.New("目标节点或差异筛选条件无效"))
		return
	}
	if b.Config.Name > b.pair.peer.ID {
		var out json.RawMessage
		if e := b.pairCall(r.Context(), "POST", "/api/ha/preview", q, &out); e != nil {
			platform.Error(w, 409, e)
			return
		}
		platform.JSON(w, 200, out)
		return
	}
	var page pairPage
	var err error
	if q.Token != "" {
		page, err = b.pair.preview(q.Token, q.Actor)
	} else {
		page, err = b.buildPreview(r.Context(), q)
	}
	if err != nil {
		platform.Error(w, 409, err)
		return
	}
	if page.Target != q.Target {
		platform.Error(w, 409, errors.New("交接目标变化，请重新预览"))
		return
	}
	if q.Size == 0 {
		q.Size = 25
	}
	offset := (max(1, q.Page) - 1) * q.Size
	search := strings.ToLower(strings.TrimSpace(q.Query))
	rows := page.Changes
	page.Changes = []model.Change{}
	for _, row := range rows {
		if q.Category != "" && q.Category != row.Kind {
			continue
		}
		action := "change"
		if emptySide(row.Before) {
			action = "add"
		} else if emptySide(row.After) {
			action = "remove"
		}
		if q.Action != "" && action != q.Action {
			continue
		}
		if search != "" {
			raw, _ := json.Marshal(row)
			if !strings.Contains(strings.ToLower(string(raw)), search) {
				continue
			}
		}
		page.Total++
		if page.Total > offset && len(page.Changes) < q.Size {
			page.Changes = append(page.Changes, row)
		}
	}
	platform.JSON(w, 200, page)
}

// 令牌只在协调端短期存活，任务持久化后按指纹重试，不向探测接口回传令牌。
func (b *Backend) validateSwitch(ctx context.Context, request pairTask) (pairTask, error) {
	token := request.Token
	request.Token = ""
	if request.ID == "" || request.Actor == "" || len(request.Actor) > 256 || len(request.ID) > 128 {
		return request, errors.New("切换操作标识或操作者无效")
	}
	b.writeMu.Lock()
	saved := b.pair.meta.Task
	b.writeMu.Unlock()
	if saved != nil && saved.ID == request.ID {
		if model.Hash(*saved) != model.Hash(request) {
			return request, errors.New("相同操作 ID 不可用于其他交接")
		}
		return request, nil
	}
	page, err := b.pair.preview(token, request.Actor)
	if err != nil {
		return request, err
	}
	task := page.pairTask
	task.Actor = request.Actor
	task.ID = request.ID
	task.Token = ""
	if model.Hash(task) != model.Hash(request) || !page.CanSwitch && !page.CanForce {
		return request, errors.New("交接请求与预览不一致或操作不可用")
	}
	b.writeMu.Lock()
	x := b.pairStatusLocked()
	b.writeMu.Unlock()
	var y pairStatus
	if err = b.pairCall(ctx, "POST", "/api/ha/probe", x, &y); err != nil {
		return request, err
	}
	ok, force, why := b.pairSwitchEligibility(x, y)
	if !ok && !force || force != task.Force {
		return request, errors.New("交接条件变化，请重新预览。" + why)
	}
	for n, node := range []pairStatus{x, y} {
		before := page.Nodes[n]
		if before.Hash != node.Hash || before.Generation != node.Generation || before.Primary != node.Primary || before.ReceiptHash != node.ReceiptHash {
			return request, errPairChanged
		}
	}
	return request, nil
}
