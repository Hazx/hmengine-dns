// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hmengine-dns/controller/internal/platform"
	_ "modernc.org/sqlite"
)

type eventJournal struct {
	sqliteVersion string
	db            *sql.DB
	writer        sync.Mutex
	pending       []map[string]any // 由 metricsMu 保护，关联同一轮的转发事件后发布
	collecting    bool
	lastCleanup   time.Time
}

// 驱动对每个物理连接执行 _pragma，断线重建后仍采用相同设置。
// 读取历史走独立的只读句柄，避免长查询占用事件写入连接。
func journalConnection(file string, readOnly bool) (*sql.DB, error) {
	path, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	u := url.URL{Path: filepath.ToSlash(path)}
	params := url.Values{"_pragma": {"busy_timeout(3000)", "foreign_keys(ON)", "synchronous(FULL)"}}
	if readOnly {
		params.Set("mode", "ro")
		params.Add("_pragma", "query_only(ON)")
	} else {
		params.Add("_pragma", "journal_mode(WAL)")
	}
	db, err := sql.Open("sqlite", "file:"+u.EscapedPath()+"?"+params.Encode())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func (c *Controller) openJournal(file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	db, err := journalConnection(file, false)
	if err != nil {
		return err
	}
	var version, mode string
	if err = db.QueryRow("SELECT sqlite_version(), journal_mode FROM pragma_journal_mode").Scan(&version, &mode); err != nil || mode != "wal" {
		db.Close()
		if err != nil {
			return err
		}
		return errors.New("事件库未启用 WAL，请检查数据目录和写入权限")
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS node_log(id TEXT PRIMARY KEY,node TEXT NOT NULL,at INTEGER NOT NULL,data BLOB NOT NULL);
 CREATE INDEX IF NOT EXISTS node_log_order ON node_log(at DESC,id DESC);
 CREATE INDEX IF NOT EXISTS node_log_name ON node_log(node,at DESC);
 CREATE TABLE IF NOT EXISTS expiry_notice (scope TEXT NOT NULL,cycle TEXT NOT NULL,expires INTEGER NOT NULL, PRIMARY KEY(scope,cycle));
 CREATE TABLE IF NOT EXISTS events (
 id INTEGER PRIMARY KEY, at INTEGER NOT NULL, node TEXT NOT NULL, category TEXT NOT NULL,
 level TEXT NOT NULL, message TEXT NOT NULL, identity TEXT NOT NULL, payload TEXT NOT NULL,
 started INTEGER, ended INTEGER);
 CREATE INDEX IF NOT EXISTS event_time ON events(at);
 CREATE INDEX IF NOT EXISTS event_active ON events(identity) WHERE ended IS NULL AND started IS NOT NULL;
 CREATE INDEX IF NOT EXISTS event_node ON events(node);`)
	if err != nil {
		db.Close()
		return err
	}
	if _, err = db.Exec("UPDATE node_log SET data=json_set(CAST(data AS TEXT),'$.result','unknown','$.message','控制器已重启，请核对回执') WHERE json_extract(CAST(data AS TEXT),'$.result')='running'"); err != nil {
		db.Close()
		return err
	}
	if err = c.initAudit(db, file); err != nil {
		db.Close()
		return err
	}
	if c.Links != nil {
		if _, err = db.Exec("CREATE TABLE IF NOT EXISTS controller_identity (id INTEGER PRIMARY KEY CHECK(id=1), instance TEXT NOT NULL); INSERT OR IGNORE INTO controller_identity(id,instance) VALUES(1,lower(hex(randomblob(16))))"); err != nil {
			db.Close()
			return err
		}
		var id string
		if err = db.QueryRow("SELECT instance FROM controller_identity WHERE id=1 AND length(instance)=32 AND instance NOT GLOB '*[^0-9a-f]*'").Scan(&id); err != nil {
			db.Close()
			return errors.New("控制器实例身份无效")
		}
		c.Links.SetInstance(id)
	}
	c.journal = &eventJournal{db: db, sqliteVersion: version}
	if err = c.pruneEvents(time.Now()); err == nil {
		err = c.loadEvents()
		if err == nil {
			err = c.restoreMarks()
		}
	}
	if err != nil {
		db.Close()
	}
	return err
}

func (c *Controller) pruneEvents(now time.Time) error {
	j := c.journal
	cutoff := now.AddDate(0, 0, -c.Config.EventDays).UnixMilli()
	var maxID int64
	if err := j.db.QueryRow("SELECT COALESCE(max(id),0) FROM events").Scan(&maxID); err != nil {
		return err
	}
	// 主键按写入顺序分配，按时间删除后可能存在空洞。
	var excess sql.NullInt64
	if maxID > int64(c.Config.EventLimit) {
		if err := j.db.QueryRow("SELECT (SELECT id FROM events ORDER BY id DESC LIMIT 1 OFFSET ?)", c.Config.EventLimit).Scan(&excess); err != nil {
			return err
		}
	}
	for {
		result, err := j.db.Exec("DELETE FROM events WHERE id IN (SELECT id FROM events WHERE at<? OR id<=? LIMIT 500)", cutoff, excess.Int64)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n < 500 {
			break
		}
	}
	if err := c.pruneAudit(now); err != nil {
		return err
	}
	j.lastCleanup = now
	c.console.cleaned.Store(now.UnixMilli())
	return nil
}

// 重启后重新建立未解除事件的判定状态，下一轮有效采样继续原告警。
func (c *Controller) loadEvents() error {
	rows, err := c.journal.db.Query(`SELECT payload,started IS NOT NULL AND ended IS NULL,recent FROM
 (SELECT *, id IN (SELECT id FROM events ORDER BY id DESC LIMIT 10) AS recent FROM events)
 WHERE recent OR (started IS NOT NULL AND ended IS NULL) ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	c.alerts = map[alertKey]any{}
	c.incidents = map[alertKey]string{}
	c.pathStates = map[string]map[pathSource]*pathState{}
	for rows.Next() {
		var raw []byte
		var active, recent bool
		if err := rows.Scan(&raw, &active, &recent); err != nil {
			return err
		}
		var e struct {
			alertKey
			Time     time.Time `json:"time"`
			Value    any       `json:"value"`
			Incident string    `json:"incident"`
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		if recent {
			item := map[string]any{"time": e.Time, "kind": e.Kind, "node": e.Node, "value": e.Value}
			if e.Source.Path != "" {
				item["source"] = e.Source
			}
			if e.Incident != "" {
				item["incident"] = e.Incident
			}
			c.events = append(c.events, item)
		}
		if !active {
			continue
		}
		if _, exists := c.node(e.Node); !exists && !strings.HasPrefix(e.Kind, "controller_") && !strings.HasPrefix(e.Kind, "backup_") && e.Kind != "schedule_error" && !haGroupKind(e.Kind) {
			c.endMonitoring(e.alertKey)
			continue
		}
		c.alerts[e.alertKey] = e.Value
		c.alertStart(e.alertKey, e.Time)
		if e.Incident != "" {
			c.incidents[e.alertKey] = e.Incident
		}
		if e.Source.Path != "" || strings.HasPrefix(e.Kind, "dns_latency") {
			if strings.HasSuffix(e.Kind, "_critical") {
				prior := e.alertKey
				prior.Kind = strings.TrimSuffix(prior.Kind, "_critical")
				delete(c.alerts, prior)
				delete(c.incidents, prior)
			}
			if c.pathStates[e.Node] == nil {
				c.pathStates[e.Node] = map[pathSource]*pathState{}
			}
			p := c.pathStates[e.Node][e.Source]
			if p == nil {
				p = &pathState{}
				c.pathStates[e.Node][e.Source] = p
			}
			if e.Kind == "upstream_failure" {
				p.failure.active = e.Kind
			} else {
				p.latency.active = e.Kind
			}
		}
	}
	return rows.Err()
}

// 目标从配置中移除只终止跟踪，不合成恢复告警。
func (c *Controller) endMonitoring(k alertKey) {
	if c.journal != nil {
		c.journal.pending = append(c.journal.pending, map[string]any{"time": time.Now(), "node": k.Node, "source": k.Source, "kind": k.Kind, "retired": true})
	}
}

func (c *Controller) flushEvents() {
	j := c.journal
	if j == nil {
		return
	}
	j.writer.Lock()
	defer j.writer.Unlock()
	c.metricsMu.Lock()
	if j.collecting {
		c.metricsMu.Unlock()
		return
	}
	batch := j.pending
	j.pending = nil
	c.metricsMu.Unlock()
	if len(batch) > 0 {
		if err := saveEvents(j.db, batch); err != nil {
			c.console.failed.Store(true)
			log.Printf("事件写入失败，保留队列重试：%v", err)
			c.metricsMu.Lock()
			j.pending = append(batch, j.pending...)
			if len(j.pending) > c.Config.EventLimit {
				log.Printf("事件队列已达保留上限，移除最早的 %d 条", len(j.pending)-c.Config.EventLimit)
				j.pending = j.pending[len(j.pending)-c.Config.EventLimit:]
			}
			c.metricsMu.Unlock()
			return
		}
	}
	if len(batch) > 0 {
		c.console.failed.Store(false)
		c.console.stored.Store(time.Now().UnixMilli())
	}
	if len(batch) > 0 || time.Since(j.lastCleanup) >= time.Hour {
		if err := c.pruneEvents(time.Now()); err != nil {
			c.console.failed.Store(true)
			log.Printf("清理事件失败：%v", err)
		}
	}
}

func eventLabels(kind string, source pathSource) (level, category, message string) {
	if kind == "audit_risk" {
		return "信息", "操作审计", "高风险操作"
	}
	recovered := strings.HasSuffix(kind, "_recovered")
	plain := strings.TrimSuffix(kind, "_recovered")
	if label := commLabel(plain); label != "" {
		if recovered {
			return "恢复", "节点连接", label + " · 已解除"
		}
		if strings.HasSuffix(plain, "_critical") {
			return "严重", "节点连接", label
		}
		return "提醒", "节点连接", label
	}
	if label := storageLabel(plain); label != "" {
		if recovered {
			return "恢复", "存储异常", label + " · 已解除"
		}
		if strings.HasSuffix(plain, "_critical") {
			return "严重", "存储异常", label
		}
		return "提醒", "存储异常", label
	}
	base, peer, _ := strings.Cut(plain, "/")
	category = "节点连接"
	level = "异常"
	switch base {
	case "master_change", "backup_ok":
		level = "信息"
	case "maintenance", "planned_heartbeat":
		level = "信息"
	case "paused", "replication_lag", "cluster_sync", "backend_unhealthy", "dns_error_rate":
		level = "提醒"
	}
	if strings.Contains(base, "latency") || base == "upstream_failure" {
		level = "提醒"
		category = "解析延迟"
	}
	if strings.HasPrefix(base, "cache_") {
		level = "提醒"
		category = "缓存异常"
	}
	if strings.HasSuffix(base, "_critical") {
		level = "严重"
	}
	switch base {
	case "backup_damaged", "backup_directory", "backup_index", "backup_full", "backup_exhausted", "schedule_error":
		level = "严重"
	case "backup_late", "backup_space", "backup_cleanup", "backup_uncertain", "backup_failed":
		level = "提醒"
	case "backup_restored":
		level = "信息"
	}
	if strings.HasPrefix(base, "backup_") {
		category = "定时备份"
	}
	if strings.HasPrefix(base, "engine_") {
		category = "解析引擎"
		level = "提醒"
		if base == "engine_index" {
			level = "严重"
		}
	}
	if strings.HasPrefix(base, "controller_") {
		category = "控制器"
		level = "严重"
	}
	if strings.HasPrefix(base, "ha_") || base == "no_master" || base == "replication_error" || base == "replication_conflict" || base == "peer_offline" {
		level = haSeverity(base)
		category = "数据同步"
	}
	if recovered {
		level = "恢复"
	}
	switch base {
	case "record_expiring", "record_expired":
		category = "记录到期"
		level = "提醒"
	case "dns_error_rate":
		category = "解析错误"
	case "stale_cache_mode", "cache_latency", "cache_latency_critical":
		category = "缓存异常"
	case "replication_lag", "replication_error", "replication_conflict", "cluster_sync", "master_change", "no_master", "peer_offline":
		category = "数据同步"
	case "backup_failed", "backup_ok", "schedule_error":
		category = "定时备份"
	case "audit_transfer", "storage_error":
		category = "存储异常"
	}
	if source.Path == "upstream" {
		category = "上游异常"
	}
	labels := eventMessages[base]
	message = labels[0]
	if recovered {
		message = labels[1]
	}
	if message == "" {
		message = map[string]string{"cache": "网关缓存响应", "local": "后端本地解析", "forward": "网关转发", "upstream": "上游"}[source.Path]
		if source.Tier == "bootstrap" {
			message = "引导 DNS"
		}
		if source.Protocol != "" {
			message += " " + map[string]string{"https": "DoH", "tls": "DoT", "udp": "UDP", "tcp": "TCP"}[source.Protocol]
		}
		switch {
		case base == "upstream_failure" && recovered:
			message += "请求失败率恢复正常"
		case base == "upstream_failure":
			message += "请求失败率偏高"
		case recovered:
			message += "延迟恢复正常"
		case level == "严重":
			message += "延迟严重超限"
		default:
			message += "延迟偏高"
		}
		if source.Address != "" {
			message += " · " + source.Address
		}
	}
	if peer != "" {
		message += " · " + peer
	}
	return
}

func saveEvents(db *sql.DB, events []map[string]any) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range events {
		kind := e["kind"].(string)
		node := e["node"].(string)
		src, _ := e["source"].(pathSource)
		at := e["time"].(time.Time).UnixMilli()
		level, category, message := eventLabels(kind, src)
		if detail, ok := e["value"].(string); ok && category == "存储异常" && detail != "" && detail != message {
			message += " · " + detail
		}
		base := strings.TrimSuffix(strings.TrimSuffix(kind, "_recovered"), "_critical")
		key, _ := json.Marshal(alertKey{Node: node, Kind: base, Source: src})
		if e["retired"] == true {
			if _, err := tx.Exec("UPDATE events SET ended=?,payload=json_set(payload,'$.retired',1) WHERE identity=? AND started IS NOT NULL AND ended IS NULL", at, string(key)); err != nil {
				return err
			}
			continue
		}
		var started, ended any
		if category == "记录到期" {
			if _, err = tx.Exec("INSERT INTO expiry_notice(scope,cycle,expires) VALUES(?,?,?)", e["scope"], e["cycle"], e["expires"]); err != nil {
				return err
			}
		} else if level != "信息" {
			var first int64
			err = tx.QueryRow(`SELECT started FROM events WHERE identity=? AND started IS NOT NULL AND ended IS NULL LIMIT 1`, string(key)).Scan(&first)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if err == nil {
				started = first
			}
			if level == "恢复" {
				ended = at
				if _, err = tx.Exec(`UPDATE events SET ended=? WHERE identity=? AND started IS NOT NULL AND ended IS NULL`, at, string(key)); err != nil {
					return err
				}
			} else if started == nil {
				started = at
			}
		}
		if v, ok := e["value"].(forwardAlert); ok && v.SlowFailures > 0 {
			message = fmt.Sprintf("网关转发 %d 次，%d 次耗时超过 %g ms 且失败", v.Samples, v.SlowFailures, v.CriticalMS)
		}
		if v, ok := e["value"].(map[string]float64); ok && kind == "upstream_failure" && v["failures"] == v["timeouts"] {
			message = strings.Replace(message, "请求失败率偏高", "请求持续超时", 1)
		}
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(at,node,category,level,message,identity,payload,started,ended) VALUES(?,?,?,?,?,?,?,?,?)`, at, node, category, level, message, string(key), string(raw), started, ended)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

type eventPage struct {
	Rows  []map[string]any `json:"rows"`
	Nodes []string         `json:"nodes"`
	Page  int              `json:"page"`
	Total int              `json:"total"`
}

var invalidFilter = errors.New("事件查询参数无效")

func (c *Controller) eventResponse(w http.ResponseWriter, r *http.Request, _ session) {
	if c.journal == nil {
		platform.Error(w, 503, errors.New("事件库不可用"))
		return
	}
	p, err := c.queryEvents(r)
	if err == invalidFilter {
		platform.Error(w, 400, err)
		return
	}
	if err != nil {
		if r.Context().Err() == nil {
			log.Printf("查询事件失败：%v", err)
			platform.Error(w, 500, errors.New("查询事件失败"))
		}
		return
	}
	platform.JSON(w, 200, p)
}
func (c *Controller) queryEvents(r *http.Request) (eventPage, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	q := r.URL.Query()
	out := eventPage{Rows: []map[string]any{}, Nodes: []string{}, Page: 1}
	size := 25
	var err error
	if q.Has("page") {
		out.Page, err = strconv.Atoi(q.Get("page"))
		if err != nil || out.Page < 1 {
			return out, invalidFilter
		}
	}
	if q.Has("size") {
		size, err = strconv.Atoi(q.Get("size"))
		if err != nil || size != 25 && size != 50 && size != 100 && size != 200 {
			return out, invalidFilter
		}
	}
	order := map[string]string{"": "at", "time": "at", "node": "node", "level": "level", "message": "message", "category": "category", "state": "ended IS NULL AND started IS NOT NULL", "duration": "COALESCE(ended,unixepoch()*1000)-started"}[q.Get("sort")]
	if order == "" || q.Get("dir") != "" && q.Get("dir") != "asc" && q.Get("dir") != "desc" {
		return out, invalidFilter
	}
	dir := " DESC"
	if q.Get("dir") == "asc" {
		dir = " ASC"
	}
	where := " WHERE 1=1"
	args := []any{}
	for _, k := range []string{"node", "category", "level"} {
		if v := q.Get(k); v != "" {
			where += " AND " + k + "=?"
			args = append(args, v)
		}
	}
	if q.Get("active") == "1" {
		where += " AND started IS NOT NULL AND ended IS NULL"
	}
	var start int64
	for _, k := range []string{"from", "to"} {
		if raw := q.Get(k); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return out, invalidFilter
			}
			if k == "from" {
				where += " AND at>=?"
				start = t.UnixMilli()
			} else {
				if t.UnixMilli() < start {
					return out, invalidFilter
				}
				where += " AND at<=?"
			}
			args = append(args, t.UnixMilli())
		}
	}
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		if len(v) > 1024 {
			return out, invalidFilter
		}
		where += " AND instr(lower(node||' '||message||' '||category||' '||level||' '||payload),?)>0"
		args = append(args, strings.ToLower(v))
	}
	tx, err := c.journal.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, "SELECT count(*) FROM events"+where, args...).Scan(&out.Total)
	if err != nil {
		return out, err
	}
	out.Page = min(out.Page, max(1, (out.Total+size-1)/size))
	nodes, err := tx.QueryContext(ctx, "SELECT DISTINCT node FROM events ORDER BY node")
	if err != nil {
		return out, err
	}
	defer nodes.Close()
	for nodes.Next() {
		var n string
		if err = nodes.Scan(&n); err != nil {
			return out, err
		}
		out.Nodes = append(out.Nodes, n)
	}
	if err = nodes.Err(); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,payload,level,category,message,started,ended FROM events"+where+" ORDER BY "+order+dir+",id"+dir+" LIMIT ? OFFSET ?", append(args, size, (out.Page-1)*size)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var level, cat, msg string
		var id int64
		var started, ended sql.NullInt64
		if err = rows.Scan(&id, &raw, &level, &cat, &msg, &started, &ended); err != nil {
			return out, err
		}
		var item map[string]any
		if err = json.Unmarshal(raw, &item); err != nil {
			return out, err
		}
		item["id"], item["level"], item["category"], item["message"] = id, level, cat, msg
		if started.Valid {
			item["started"] = started.Int64
		}
		if ended.Valid {
			item["ended"] = ended.Int64
		}
		out.Rows = append(out.Rows, item)
	}
	return out, rows.Err()
}

var eventMessages = map[string][2]string{
	"cache_pressure":          {"缓存接近容量上限且淘汰频繁", "缓存淘汰压力恢复正常"},
	"cache_hit_drop":          {"可缓存请求命中率持续下降", "可缓存请求命中率恢复正常"},
	"cache_prefetch":          {"缓存预刷新失败率偏高", "缓存预刷新失败率恢复正常"},
	"cache_full":              {"缓存频繁整代失效", "缓存整代失效频率恢复正常"},
	"cache_outage_critical":   {"故障缓存持续无法满足请求", "故障缓存未命中告警解除"},
	"cache_overload_critical": {"网关回源并发额度持续耗尽", "网关回源并发恢复正常"},
	"engine_certificate":      {"上游证书即将到期或已到期", "上游证书到期提醒解除"},
	"engine_down":             {"记录集存在异常地址", "记录集地址恢复正常"},
	"engine_checks":           {"记录集检查目标未授权", "记录集检查授权正常"},
	"engine_index":            {"解析索引加载失败", "解析索引已恢复"},

	"record_expiring":           {"域名记录即将到期", ""},
	"record_expired":            {"域名记录已到期", ""},
	"collect_error":             {"节点状态或指标采集失败", "采集恢复正常"},
	"dns_error_rate":            {"解析错误率超过阈值", "解析错误率恢复正常"},
	"dns_latency_critical":      {"P95 延迟严重超限", "严重延迟告警解除"},
	"dns_latency":               {"P95 延迟超过阈值", "延迟告警解除"},
	"backend_unhealthy":         {"后端心跳异常", "后端心跳恢复"},
	"stale_cache_mode":          {"所有后端失联，已进入故障缓存模式", "已退出故障缓存模式"},
	"storage_error":             {"业务存储异常", "业务存储恢复正常"},
	"audit_transfer":            {"审计存储或转存异常", "审计转存恢复正常"},
	"ha_elections":              {"Raft 频繁重新选举", "Raft 选举频率恢复正常"},
	"ha_tolerance":              {"Raft 已达到故障容忍上限", "Raft 冗余恢复"},
	"ha_quorum_critical":        {"Raft 失去多数派", "Raft 多数派恢复"},
	"ha_raft_lag":               {"Raft 成员落后或正在恢复", "Raft 成员已追平"},
	"ha_snapshot_critical":      {"集群快照生成或恢复失败", "集群快照恢复正常"},
	"ha_disk_critical":          {"复制日志或快照可用空间不足", "复制日志及快照空间恢复正常"},
	"ha_identity_critical":      {"节点与集群身份不一致", "集群身份检查恢复正常"},
	"ha_node_identity_critical": {"节点身份与纳管配置不一致", "纳管节点身份恢复正常"},
	"ha_switch_critical":        {"主备交接超时或发生异常", "主备交接异常已解除"},
	"ha_protected_critical":     {"主备复制积压触发写入保护", "主备积压保护已解除"},
	"ha_stale_health":           {"业务服务健康检查结果已过期", "业务服务健康检查结果已更新"},
	"ha_publish_critical":       {"业务已落库但解析索引未生效", "解析索引已生效"},
	"peer_offline":              {"主备节点失联", "主备连接恢复"},
	"no_master":                 {"集群没有可确认的可写主节点", "集群已恢复可写主节点"},
	"replication_conflict":      {"主备数据冲突，需要管理员确认", "主备冲突已解除"},
	"replication_error":         {"复制异常", "复制恢复正常"},
	"replication_lag":           {"数据同步滞后", "已追平同步进度"},
	"cluster_sync":              {"节点数据正在同步", "节点数据已同步"},
	"paused":                    {"解析服务已暂停", "解析服务已恢复"},
	"maintenance":               {"计划维护中", "计划维护结束"},
	"maintenance_error":         {"维护状态异常", "维护状态恢复"},
	"planned_heartbeat":         {"后端计划维护", "后端维护结束"},
	"backup_exhausted":          {"自动备份重试耗尽", "自动备份重试异常解除"},
	"backup_late":               {"自动备份已逾期", "备份逾期解除"},
	"backup_damaged":            {"备份文件缺失、损坏或不兼容", "备份文件异常解除"},
	"backup_directory":          {"备份目录不可用", "备份目录恢复正常"},
	"backup_index":              {"备份清单或索引异常", "备份索引恢复正常"},
	"backup_space":              {"备份磁盘空间提醒", "备份磁盘空间提醒解除"},
	"backup_full":               {"备份磁盘可用空间严重不足", "备份磁盘容量告警解除"},
	"controller_collect":        {"指标采集长时间未更新", "指标采集恢复"},
	"controller_scheduler":      {"备份调度器未更新", "备份调度器恢复"},
	"controller_events":         {"事件数据库读写异常", "事件数据库恢复"},
	"controller_audit":          {"控制器审计异常", "控制器审计恢复"},
	"controller_disk":           {"控制器磁盘空间不足或不可用", "控制器磁盘恢复"},
	"controller_backends":       {"控制器无法采集任何后端", "控制器后端连接恢复"},
	"backup_cleanup":            {"备份清理或清单修复需要处理", "备份清理恢复正常"},
	"backup_uncertain":          {"备份恢复结果待核对", "备份恢复结果已核对"},
	"backup_restored":           {"全局备份恢复已提交", ""},
	"backup_failed":             {"定时备份失败，请查看备份与恢复", "定时备份告警解除"},
	"schedule_error":            {"无法加载定时备份计划", "备份计划加载恢复正常"},
	"backup_ok":                 {"定时备份执行成功"},
	"master_change":             {"主节点发生变更"},
}
