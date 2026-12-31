// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	"hmengine-dns/backend/internal/platform"
	"hmengine-dns/backend/internal/store"
	"net/http"
	"slices"
	"time"
)

type memberCommand struct {
	ID      string `json:"id"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Target  string `json:"target"`
	Replace string `json:"replace,omitempty"`
	Address string `json:"address,omitempty"`
	API     string `json:"api,omitempty"`
	Token   string `json:"token,omitempty"`
}
type memberPlan struct {
	Command                              memberCommand
	Term, Index, Revision                uint64
	Cluster, Instance, Digest, Directory string
	Expires                              int64
}
type memberOutcome struct {
	ID      string `json:"id"`
	Found   bool   `json:"found"`
	Result  string `json:"result"`
	Message string `json:"message"`
}

func (b *Backend) clusterRoutes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/ha/audit-conflicts", wrap(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Limit int `json:"limit"`
		}
		if e := platform.Decode(w, r, &q); e != nil || q.Limit < 1 || q.Limit > 100 || b.pair == nil {
			platform.Error(w, 400, errors.New("请指定主备节点和 1 到 100 的查询条数"))
			return
		}
		rows, e := b.Store.RecoveryConflicts(q.Limit)
		if e != nil {
			platform.Error(w, 503, e)
			return
		}
		platform.JSON(w, 200, map[string]any{"items": rows})
	}))
	mux.HandleFunc("GET /api/cluster/peer", wrap(func(w http.ResponseWriter, r *http.Request) {
		if b.Raft == nil {
			platform.Error(w, 409, errors.New("本节点不是 Raft 成员"))
			return
		}
		if !b.raftCaller(r) {
			platform.Error(w, 403, errors.New("集群成员身份不匹配"))
			return
		}
		platform.JSON(w, 200, b.selfInfo())
	}))
	for _, mode := range []string{"preview", "apply", "receipt"} {
		mux.HandleFunc("POST /api/cluster/"+mode, wrap(func(w http.ResponseWriter, r *http.Request) {
			if b.Raft == nil {
				platform.Error(w, 409, errors.New("当前节点未启用 Raft"))
				return
			}
			var cmd memberCommand
			if err := platform.Decode(w, r, &cmd); err != nil || cmd.ID == "" || cmd.Actor == "" || len(cmd.ID) > 128 || len(cmd.Actor) > 256 || len(cmd.Token) > 128 {
				platform.Error(w, 400, errors.New("请提供成员操作标识及操作人"))
				return
			}
			result, err := b.memberAction(r.Context(), mode, cmd)
			if err != nil {
				platform.Error(w, 409, err)
				return
			}
			platform.JSON(w, 200, result)
		}))
	}
}
func (b *Backend) membershipReceipt(cmd memberCommand) (memberOutcome, error) {
	out := memberOutcome{ID: cmd.ID, Result: "unknown", Message: "本节点没有可确认的操作结果，请核对原主节点及已提交成员"}
	ev, err := b.Store.GetEvent(cmd.ID)
	if err != nil || ev == nil {
		return out, err
	}
	var plan memberPlan
	if ev.Actor != cmd.Actor || json.Unmarshal([]byte(ev.Detail), &plan) != nil || ev.Action != "raft."+plan.Command.Action || plan.Command.ID != cmd.ID {
		return out, errors.New("成员操作回执不匹配")
	}
	if cmd.Action != "" && (cmd.Action != plan.Command.Action || cmd.Target != plan.Command.Target || cmd.Replace != plan.Command.Replace) {
		return out, errors.New("操作 ID 已用于不同内容")
	}
	out.Found = true
	out.Result = ev.Result
	out.Message = map[string]string{"success": "操作已确认", "partial": "部分变更已提交，请重新核对成员并预览剩余操作", "failed": "操作未执行，请重新预览", "unknown": "结果待核对，请勿重复提交", "requested": "已受理，等待核对最终结果"}[ev.Result]
	if ev.Result == "requested" || ev.Result == "unknown" || ev.Result == "partial" {
		// 后续管理员可能发起同目标操作，现状不能代替按操作 ID 持久化的回执。
		set := b.ha.committed.Load()
		q := plan.Command
		target, exists := set.member(q.Target)
		_, victim := set.member(q.Replace)
		complete := false
		if q.Action == "transfer" {
			me := b.selfInfo()
			complete = me.Term > plan.Term && me.Master == q.Target && me.Master != "" && b.Raft.State() == raft.Follower
		} else if set != nil && set.Index > plan.Index {
			switch q.Action {
			case "join":
				complete = exists
			case "promote":
				complete = exists && target.Suffrage == raft.Voter
			case "remove":
				complete = !exists
			case "replace":
				complete = !victim && exists && target.Suffrage == raft.Voter
			}
		}
		if ev.Result == "requested" {
			out.Result = "unknown"
		}
		if complete {
			out.Message = "目标状态已达成，原操作结果仍需核对"
		}
	}
	return out, nil
}
func (b *Backend) memberPreflight(ctx context.Context, c memberCommand) (memberPlan, []string, error) {
	var plan memberPlan
	warnings := []string{}
	fail := func(msg string) (memberPlan, []string, error) { return plan, nil, errors.New(msg) }
	if e := b.verifyPrimary(ctx); e != nil {
		return fail("无法确认领导权和多数派")
	}
	set := b.ha.committed.Load()
	if set == nil || set.Index == 0 || !slices.Equal(b.Raft.GetConfiguration().Configuration().Servers, set.Servers) {
		return fail("成员配置正在提交")
	}
	candidate, known := b.registered(c.Target)
	if !known || c.Target == "" || c.Target == b.Config.Name || c.Replace == b.Config.Name || c.Target == c.Replace {
		return fail("目标未预先登记、与原节点相同或为当前主节点，请先转移领导权")
	}
	if c.Address != "" && c.Address != candidate.Raft || c.API != "" && c.API != candidate.API {
		return fail("地址与配置中的成员目录不一致")
	}
	if c.Action != "replace" && c.Replace != "" {
		return fail("非替换操作不应指定原成员")
	}
	target, exists := set.member(c.Target)
	victim, hasOld := set.member(c.Replace)
	switch c.Action {
	case "join":
		if exists {
			return fail("节点已加入")
		}
	case "promote":
		if !exists || target.Suffrage != raft.Nonvoter {
			return fail("仅已追平的非投票成员可升票")
		}
	case "replace":
		if !exists || !hasOld || victim.Suffrage != raft.Voter || target.Suffrage != raft.Nonvoter {
			return fail("请先将替代节点以非投票成员加入并等待追平")
		}
	case "remove":
		if !exists {
			return fail("待移除节点不属于集群")
		}
	case "transfer":
		if !exists || target.Suffrage != raft.Voter {
			return fail("仅可向投票成员转移领导权")
		}
	default:
		return fail("未知成员操作")
	}
	me := b.selfInfo()
	o := b.probeMembers(ctx, set)
	if c.Action == "join" {
		v, e := b.queryPeer(ctx, c.Target)
		if e != nil || v.Config != 0 || v.Master != "" || v.Revision != 0 || v.Durable != 0 || v.Committed != 0 || v.Confirmed {
			return fail("候选节点必须使用独立空数据目录，不得单独引导")
		}
		o.nodes[c.Target] = v
	}
	if !b.quorumConfirmed() || b.ha.committed.Load() != set || me.Term != b.Raft.CurrentTerm() {
		return fail("预检期间领导权或成员发生变化")
	}
	voters, online := 0, 0
	for _, srv := range set.Servers {
		name := string(srv.ID)
		if srv.Suffrage != raft.Voter {
			continue
		}
		if c.Action == "remove" && name == c.Target || c.Action == "replace" && name == c.Replace {
			continue
		}
		voters++
		if v, ok := o.nodes[name]; ok && v.Storage && v.Config == set.Index && v.Master == me.Name && v.Term == me.Term && v.Confirmed {
			online++
		}
	}
	used := map[string]bool{}
	for id, v := range o.nodes {
		if v.Directory != me.Directory || used[v.Instance] {
			return fail("节点目录或实例身份不一致")
		}
		used[v.Instance] = true
		if id != c.Target && id != c.Replace && v.Storage && v.Revision != me.Revision {
			warnings = append(warnings, id+" 正在追赶数据")
		}
	}
	peer, reachable := o.nodes[c.Target]
	if c.Action != "remove" && (!reachable || !peer.Storage) {
		return fail("目标节点不可达或业务存储异常")
	}
	if c.Action == "transfer" || c.Action == "promote" || c.Action == "replace" {
		if peer.Digest != me.Digest || peer.Revision != me.Revision || peer.Live != me.Revision || peer.Durable != me.Durable || peer.Config != set.Index || peer.Term != me.Term || peer.Master != me.Name || !peer.Confirmed {
			return fail("目标节点尚未确认当前成员关系、业务数据及解析版本")
		}
		if c.Action == "transfer" && !peer.Ready {
			return fail("目标未准备好承接解析")
		}
	}
	if c.Action == "promote" || c.Action == "replace" {
		voters++
		online++
	}
	if voters < 3 || online < voters/2+1 {
		return fail("变更后必须保留至少三个投票成员和可用多数派")
	}
	if c.Action == "replace" && online < (voters+1)/2+1 {
		return fail("先升票再移除期间无法维持多数派")
	}
	if voters%2 == 0 {
		warnings = append(warnings, "投票成员将为偶数，请核对故障容忍能力")
	}
	if c.Action == "remove" || c.Action == "replace" {
		warnings = append(warnings, "请同步核对网关和控制器纳管列表，退役节点保留原数据目录并停止服务")
	}
	c.Token = ""
	c.API = ""
	c.Address = ""
	plan = memberPlan{Command: c, Term: me.Term, Index: set.Index, Revision: me.Revision, Cluster: me.Cluster, Digest: me.Digest, Instance: peer.Instance, Directory: me.Directory}
	return plan, warnings, nil
}
func (b *Backend) memberAction(ctx context.Context, mode string, c memberCommand) (any, error) {
	if mode == "receipt" {
		return b.membershipReceipt(c)
	}
	prior, e := b.membershipReceipt(c)
	if e != nil {
		return nil, e
	}
	if prior.Found {
		return prior, nil
	}
	select {
	case b.ha.busy <- struct{}{}:
	default:
		return nil, errors.New("正在处理写入或其他成员变更")
	}
	release := true
	defer func() {
		if release {
			<-b.ha.busy
		}
	}()
	if v, e := b.membershipReceipt(c); e != nil || v.Found {
		return v, e
	}
	plan, warnings, err := b.memberPreflight(ctx, c)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if mode == "preview" {
		for token, x := range b.ha.previews {
			if x.Expires <= now {
				delete(b.ha.previews, token)
			}
		}
		if len(b.ha.previews) >= 128 {
			return nil, errors.New("待确认操作过多，请稍后重试")
		}
		token := make([]byte, 24)
		if _, err = rand.Read(token); err != nil {
			return nil, err
		}
		plan.Expires = now + 120
		key := hex.EncodeToString(token)
		b.ha.previews[key] = plan
		label := map[string]string{"join": "加入非投票成员", "promote": "提升投票资格", "replace": "先升票再替换 " + c.Replace, "remove": "移除成员", "transfer": "转移领导权"}[c.Action]
		return map[string]any{"token": key, "expires_at": plan.Expires, "description": fmt.Sprintf("%s · %s · 任期 %d · 成员版本 %d", label, c.Target, plan.Term, plan.Index), "warnings": warnings}, nil
	}
	old, ok := b.ha.previews[c.Token]
	delete(b.ha.previews, c.Token)
	plan.Expires = old.Expires
	if !ok || old != plan || old.Expires <= now {
		return nil, errors.New("预览已过期或成员、数据、领导权发生变化")
	}
	raw, _ := json.Marshal(plan)
	ev := store.Event{Actor: c.Actor, ID: c.ID, Action: "raft." + c.Action, Detail: string(raw), Time: now, Result: "requested", Risk: "high", Fingerprint: model.Hash(plan)}
	if err = b.Store.LocalEvent(ev); err != nil {
		return nil, err
	}
	release = false
	done := make(chan memberOutcome, 1)
	go func() {
		defer func() { <-b.ha.busy }()
		res := b.performMember(plan)
		ev.Result = res.Result
		if err := b.Store.FinishEvent(ev); err != nil {
			res.Result = "unknown"
			res.Message = "成员操作回执写入失败，请核对实际成员"
		}
		done <- res
	}()
	select {
	case v := <-done:
		return v, nil
	case <-ctx.Done():
	case <-time.After(3500 * time.Millisecond):
	}
	return memberOutcome{ID: c.ID, Found: true, Result: "running", Message: "操作已受理，请通过原操作 ID 核对"}, nil
}
func (b *Backend) performMember(p memberPlan) memberOutcome {
	q := p.Command
	out := memberOutcome{ID: q.ID, Found: true, Result: "failed", Message: "集群状态已变化，请重新预览"}
	if !b.quorumConfirmed() || b.Raft.CurrentTerm() != p.Term || b.ha.committed.Load().Index != p.Index {
		return out
	}
	id := raft.ServerID(q.Target)
	peer, _ := b.registered(q.Target)
	addr := raft.ServerAddress(peer.Raft)
	timeout := b.Config.Cluster.WriteTimeout
	var err error
	switch q.Action {
	case "join":
		err = b.Raft.AddNonvoter(id, addr, p.Index, timeout).Error()
	case "transfer":
		err = b.Raft.LeadershipTransferToServer(id, addr).Error()
	case "promote":
		err = b.Raft.AddVoter(id, addr, p.Index, timeout).Error()
	case "remove":
		err = b.Raft.RemoveServer(id, p.Index, timeout).Error()
	case "replace":
		f := b.Raft.AddVoter(id, addr, p.Index, timeout)
		if err = f.Error(); err == nil {
			out.Result = "partial"
			out.Message = "已提交升票，请核对当前成员后单独移除原节点"
			if b.Raft.Barrier(timeout).Error() != nil || b.Raft.CurrentTerm() != p.Term || b.ha.committed.Load().Index != f.Index() {
				return out
			}
			if err = b.Raft.RemoveServer(raft.ServerID(q.Replace), f.Index(), timeout).Error(); err != nil {
				return out
			}
		}
	}
	if err != nil {
		return memberOutcome{q.ID, true, "unknown", "成员操作结果待核对，不能直接重试"}
	}
	if q.Action != "transfer" {
		if b.Raft.Barrier(timeout).Error() != nil {
			return memberOutcome{q.ID, true, "unknown", "等待成员配置确认"}
		}
	} else {
		until := time.Now().Add(timeout)
		for {
			leader, _ := b.leader()
			if leader == q.Target && b.Raft.CurrentTerm() > p.Term {
				break
			}
			if time.Now().After(until) {
				return memberOutcome{q.ID, true, "unknown", "等待目标完成选举"}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return memberOutcome{q.ID, true, "success", "成员操作已完成"}
}
