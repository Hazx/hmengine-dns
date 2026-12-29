// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/model"
	_ "modernc.org/sqlite"
)

var ErrConflict = errors.New("配置版本冲突，请刷新后重新提交")

type Command struct {
	RequestHash        string      `json:"request_hash,omitempty"`
	RecoveryKind       string      `json:"recovery_kind,omitempty"`
	RecordAction       string      `json:"record_action,omitempty"`
	Executor           string      `json:"executor,omitempty"`
	Related            string      `json:"related,omitempty"`
	Origin             string      `json:"origin,omitempty"`
	HighRisk           bool        `json:"high_risk,omitempty"`
	ViewAction         string      `json:"view_action,omitempty"`
	PolicyAction       string      `json:"policy_action,omitempty"`
	ZoneAction         string      `json:"zone_action,omitempty"`
	Routing            bool        `json:"routing,omitempty"`
	BlockAction        string      `json:"block_action,omitempty"`
	BlockImpact        int         `json:"block_impact,omitempty"`
	RecycleOmitted     bool        `json:"recycle_omitted,omitempty"`
	RecordFingerprint  string      `json:"record_fingerprint,omitempty"`
	CommonAction       string      `json:"common_action,omitempty"`
	CommonTarget       string      `json:"common_target,omitempty"`
	CommonIncluded     bool        `json:"common_records_included,omitempty"`
	BlocksIncluded     bool        `json:"blocks_included,omitempty"`
	ID                 string      `json:"id"`
	Actor              string      `json:"actor"`
	Time               int64       `json:"time"`
	Expected           uint64      `json:"expected"`
	State              model.State `json:"state"`
	Restore            bool        `json:"restore,omitempty"`
	TrackRecordHistory bool        `json:"track_record_history,omitempty"`
}
type Event struct {
	DNSRevision     *uint64        `json:"dns_revision,omitempty"`
	Executor        string         `json:"executor,omitempty"`
	Related         string         `json:"related,omitempty"`
	Origin          string         `json:"origin,omitempty"`
	Risk            string         `json:"risk,omitempty"`
	Detail          string         `json:"detail,omitempty"`
	Fingerprint     string         `json:"fingerprint,omitempty"`
	CommonTarget    string         `json:"common_target,omitempty"`
	AffectedRecords int            `json:"affected_records,omitempty"`
	ID              string         `json:"id"`
	Actor           string         `json:"actor"`
	Time            int64          `json:"time"`
	Revision        uint64         `json:"revision"`
	Action          string         `json:"action"`
	Changes         []model.Change `json:"changes,omitempty"`
	Result          string         `json:"result,omitempty"`
}
type Result struct {
	Revision uint64 `json:"revision"`
	Error    string `json:"error,omitempty"`
}
type publishedDigest struct {
	state  *model.State
	digest string
}

func (s *Store) publishState(st *model.State) {
	pair := &publishedDigest{st, model.Hash(*st)}
	s.digest.Store(pair)
	s.State.Store(st)
	select {
	case s.notifications <- struct{}{}:
	default:
	}
}
func (s *Store) Digest(st *model.State) string {
	if p := s.digest.Load(); p != nil && st == p.state {
		return p.digest
	}
	return model.Hash(*st)
}

type Store struct {
	haState

	CleanupError    atomic.Pointer[string]
	LastCleanup     atomic.Int64
	digest          atomic.Pointer[publishedDigest]
	historyDir      string
	DB, Audi        *sql.DB
	mu              sync.Mutex
	State           atomic.Pointer[model.State]
	Healthy         atomic.Bool
	AuditError      atomic.Pointer[string]
	MaxPending      int
	MaxEvents       int
	Replication     bool
	ReplicaLogLimit int
	onFailure       func()
}

func OpenDB(path string) (*sql.DB, error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL", "PRAGMA busy_timeout=5000", "PRAGMA foreign_keys=ON"} {
		if _, e = db.Exec(q); e != nil {
			db.Close()
			return nil, e
		}
	}
	return db, nil
}
func Open(dir string) (*Store, error) {
	dir, e := filepath.Abs(dir)
	if e != nil {
		return nil, e
	}
	db, e := OpenDB(filepath.Join(dir, "business.db"))
	if e != nil {
		return nil, e
	}
	a, e := OpenDB(filepath.Join(dir, "audit.db"))
	if e != nil {
		db.Close()
		return nil, e
	}
	s := &Store{DB: db, Audi: a, historyDir: dir, MaxPending: 10000, MaxEvents: 100000}
	s.notifications = make(chan struct{}, 1)
	// 旧版历史迁移可能仅有 outbox。曾经建好的业务状态表不能被当作空目录重置。
	var hadState bool
	if e = db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='state')").Scan(&hadState); e != nil {
		s.Close()
		return nil, e
	}
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS operation_actor(id TEXT PRIMARY KEY, actor TEXT NOT NULL, request_hash TEXT NOT NULL DEFAULT '')",
		"CREATE TABLE IF NOT EXISTS recovery_conflicts(id TEXT NOT NULL,revision INTEGER NOT NULL,source TEXT NOT NULL,operation_hash TEXT NOT NULL,local_hash TEXT NOT NULL,remote_hash TEXT NOT NULL,local_data BLOB NOT NULL,remote_data BLOB NOT NULL,at INTEGER NOT NULL,selected INTEGER NOT NULL,PRIMARY KEY(id,revision,operation_hash,local_hash,remote_hash))",
		"CREATE INDEX IF NOT EXISTS recovery_conflicts_selected ON recovery_conflicts(id,selected)",
		"CREATE TABLE IF NOT EXISTS applied_state(id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)",
		"CREATE TABLE IF NOT EXISTS domain_blocks (position INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, data BLOB NOT NULL)",
		"CREATE TABLE IF NOT EXISTS common_records (position INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, data BLOB NOT NULL)",
		"CREATE TABLE IF NOT EXISTS state (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)",
		"CREATE TABLE IF NOT EXISTS operations (id TEXT PRIMARY KEY, hash TEXT NOT NULL, revision INTEGER NOT NULL)",
		"CREATE INDEX IF NOT EXISTS operation_history ON operations(revision,id)",
		"CREATE TABLE IF NOT EXISTS outbox (id TEXT PRIMARY KEY, data BLOB NOT NULL)",
	} {
		if _, e = db.Exec(q); e != nil {
			s.Close()
			return nil, e
		}
	}
	if _, e = a.Exec("CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, time INTEGER NOT NULL, data BLOB NOT NULL); CREATE INDEX IF NOT EXISTS events_time ON events(time)"); e != nil {
		s.Close()
		return nil, e
	}
	if e = s.initCatalog(); e != nil {
		s.Close()
		return nil, e
	}
	if e = ensureHistoryIndex(db, "outbox"); e == nil {
		e = ensureHistoryIndex(a, "events")
	}
	if e != nil {
		s.Close()
		return nil, e
	}
	var raw []byte
	e = db.QueryRow("SELECT data FROM state WHERE id=1").Scan(&raw)
	if e == sql.ErrNoRows {
		var orphan int
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM operations) OR EXISTS(SELECT 1 FROM domain_blocks) OR EXISTS(SELECT 1 FROM common_records) OR EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name IN ('node_binding','replica_meta'))").Scan(&orphan); err != nil || orphan != 0 || hadState {
			s.Close()
			return nil, errors.New("已有业务历史但主状态缺失，请核对完整备份")
		}
		st := model.Default()
		raw, _ = json.Marshal(st)
		_, e = db.Exec("INSERT INTO state(id,data) VALUES(1,?)", raw)
	}
	if e != nil {
		s.Close()
		return nil, e
	}
	var st model.State
	if e = json.Unmarshal(raw, &st); e != nil {
		s.Close()
		return nil, e
	}
	if e = loadLists(db, &st); e != nil {
		s.Close()
		return nil, e
	}
	migrated := model.MigrateLegacyRemarks(&st)
	if e = model.Normalize(&st); e != nil {
		s.Close()
		return nil, e
	}
	if migrated {
		plain := st
		plain.Blocks = nil
		plain.CommonRecords = nil
		raw, _ = json.Marshal(plain)
		if _, e = db.Exec("UPDATE state SET data=? WHERE id=1", raw); e != nil {
			s.Close()
			return nil, e
		}
	}
	if e = s.loadHA(&st); e != nil {
		s.Close()
		return nil, e
	}
	s.publishState(&st)
	s.Healthy.Store(true)
	return s, nil
}
func (s *Store) Close() {
	if s.DB != nil {
		s.DB.Close()
	}
	if s.Audi != nil {
		s.Audi.Close()
	}
}
func (s *Store) ApplyCommand(c Command) Result { return s.ApplyGuarded(c, nil) }

// ApplyGuarded 在事务提交前检查主备代次及最新写入权限。回调不得访问数据库或再次加锁。
func (s *Store) ApplyGuarded(c Command, check func() error) Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyCommand(c, check, nil)
}
func (s *Store) applyCommand(c Command, check func() error, applied *AppliedState) Result {
	if !s.Healthy.Load() {
		return Result{Error: "业务存储不可用，需恢复节点后继续"}
	}
	if c.ID == "" || len(c.ID) > 128 || c.Actor == "" {
		return Result{Error: "缺少操作标识或操作者"}
	}
	if e := model.Normalize(&c.State); e != nil {
		return Result{Error: e.Error()}
	}
	finger := commandHash(c)
	var oldHash string
	var oldRevision uint64
	e := s.DB.QueryRow("SELECT hash,revision FROM operations WHERE id=?", c.ID).Scan(&oldHash, &oldRevision)
	if e == nil {
		if oldHash != finger {
			return Result{Error: "操作标识已被其他请求使用"}
		}
		return Result{Revision: oldRevision}
	}
	if e != sql.ErrNoRows {
		return s.failure(e)
	}
	old := s.State.Load()
	if c.Expected != old.Revision {
		return Result{Error: ErrConflict.Error()}
	}
	change, e := s.prepareChange(old, &c, finger)
	if e != nil {
		return Result{Error: e.Error()}
	}
	if e = s.persistChange(old, change, c.Actor, check, applied); e != nil {
		if errors.Is(e, errReplicaTooLarge) || errors.Is(e, errCommitGuard) {
			return Result{Error: e.Error()}
		}
		return s.failure(e)
	}
	return Result{Revision: c.State.Revision}
}
func commandHash(c Command) string {
	if c.RecordFingerprint != "" {
		return recordReceipt(c.Actor, c.RecordFingerprint)
	}
	return model.Hash(struct {
		Actor        string
		Expected     uint64
		State        model.State
		Restore      bool   `json:",omitempty"`
		CommonAction string `json:",omitempty"`
		CommonTarget string `json:",omitempty"`
		BlockAction  string `json:",omitempty"`
		BlockImpact  int    `json:",omitempty"`
	}{c.Actor, c.Expected, c.State, c.Restore, c.CommonAction, c.CommonTarget, c.BlockAction, c.BlockImpact})
}
func applyCommonHistory(state, prior *model.State, actor string, at int64) {
	previous := prior.CommonRecords
	var recovered map[string]model.CommonRecord
	if len(state.CommonRecycleBin) < len(prior.CommonRecycleBin) {
		recovered = make(map[string]model.CommonRecord, len(prior.CommonRecycleBin))
		for _, item := range prior.CommonRecycleBin {
			recovered[item.Record.ID] = item.Record
		}
		for _, item := range state.CommonRecycleBin {
			delete(recovered, item.Record.ID)
		}
	}
	state.CommonRecords = slices.Clone(state.CommonRecords)
	oldByID := make(map[string]model.CommonRecord, len(previous))
	for _, c := range previous {
		oldByID[c.ID] = c
	}
	for i := range state.CommonRecords {
		c := &state.CommonRecords[i]
		old, ok := oldByID[c.ID]
		if !ok {
			c.CreatedBy, c.CreatedAt, c.UpdatedAt = actor, at, at
			if snapshot, ok := recovered[c.ID]; ok {
				c.CreatedBy, c.CreatedAt, c.UpdatedAt = snapshot.CreatedBy, snapshot.CreatedAt, max(at, snapshot.UpdatedAt)
			}
			continue
		}
		c.CreatedBy, c.CreatedAt, c.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
		if *c != old && at > c.UpdatedAt {
			c.UpdatedAt = at
		}
	}
}
func applyRecordHistory(state, prior *model.State, actor string, at int64) {
	previous := prior.Records
	oldByID := make(map[string]model.Record, len(previous))
	for _, record := range previous {
		oldByID[record.ID] = record
	}
	// 只从已提交的回收站取原始创建信息，忽略客户端传来的署名。
	var recovered map[string]model.Record
	if len(prior.RecycleBin) > len(state.RecycleBin) {
		recovered = make(map[string]model.Record, len(prior.RecycleBin))
		for _, item := range prior.RecycleBin {
			recovered[item.Record.ID] = item.Record
		}
		for _, item := range state.RecycleBin {
			delete(recovered, item.Record.ID)
		}
	}
	state.Records = slices.Clone(state.Records)
	for i := range state.Records {
		record := &state.Records[i]
		old, exists := oldByID[record.ID]
		if !exists {
			record.CreatedBy, record.CreatedAt, record.UpdatedAt = actor, at, at
			if archived, ok := recovered[record.ID]; ok {
				record.CreatedBy, record.CreatedAt, record.UpdatedAt = archived.CreatedBy, archived.CreatedAt, max(at, archived.UpdatedAt)
			}
			continue
		}
		record.CreatedBy, record.CreatedAt, record.UpdatedAt = old.CreatedBy, old.CreatedAt, old.UpdatedAt
		if *record != old && at > record.UpdatedAt {
			record.UpdatedAt = at
		}
	}
}
func (s *Store) failure(e error) Result {
	if s.Healthy.Swap(false) && s.onFailure != nil {
		s.onFailure()
	}
	return Result{Error: "业务存储异常: " + e.Error()}
}
func (s *Store) SetFailureHandler(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onFailure = fn
	if !s.Healthy.Load() && fn != nil {
		fn()
	}
}
func (s *Store) Admission(c Command) (*Result, error) {
	var fingerprint string
	var revision uint64
	err := s.DB.QueryRow("SELECT hash,revision FROM operations WHERE id=?", c.ID).Scan(&fingerprint, &revision)
	if err == nil {
		actual := commandHash(c)
		result := &Result{Revision: revision}
		if actual != fingerprint {
			result.Error = "操作标识已被其他请求使用"
		}
		return result, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	pending, err := s.Pending()
	if err != nil {
		return nil, err
	}
	if pending >= s.MaxPending {
		return &Result{Error: "审计待转存事件已达接收阈值，暂停新的管理写入"}, nil
	}
	return nil, nil
}
func (s *Store) Pending() (int, error) {
	var pending int
	err := s.DB.QueryRow("SELECT count(*) FROM outbox").Scan(&pending)
	return pending, err
}
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var raw []byte
	if e := s.DB.QueryRow("SELECT data FROM state WHERE id=1").Scan(&raw); e != nil {
		return e
	}
	var st model.State
	if e := json.Unmarshal(raw, &st); e != nil {
		return e
	}
	if e := loadLists(s.DB, &st); e != nil {
		return e
	}
	if e := model.Normalize(&st); e != nil {
		return e
	}
	if s.raftMode && s.Digest(s.State.Load()) != model.Hash(st) {
		return errors.New("本地业务库与已提交 Raft 状态不一致")
	}
	s.publishState(&st)
	return nil
}
func (s *Store) Drain() error {
	rows, e := s.DB.Query("SELECT id,data FROM outbox LIMIT 100")
	if e != nil {
		return e
	}
	type item struct {
		id   string
		data []byte
	}
	var items []item
	bytes := 0
	for rows.Next() {
		var x item
		if e = rows.Scan(&x.id, &x.data); e != nil {
			rows.Close()
			return e
		}
		items = append(items, x)
		bytes += len(x.data)
		if bytes >= 8<<20 {
			break
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, x := range items {
		var ev Event
		var head struct {
			ID       string
			Time     int64
			Revision uint64
		}
		if e = json.Unmarshal(x.data, &head); e != nil {
			return e
		}
		ev.ID, ev.Time, ev.Revision = head.ID, head.Time, head.Revision
		if e = s.saveEvent(ev, x.data, false); e != nil {
			return e
		}
		if _, e = s.DB.Exec("DELETE FROM outbox WHERE id=? AND data=?", x.id, x.data); e != nil {
			return e
		}
	}
	return nil
}
func (s *Store) AuditLoop(stop <-chan struct{}, retention time.Duration) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			e := s.Drain()
			if e != nil {
				v := e.Error()
				s.AuditError.Store(&v)
			} else {
				s.AuditError.Store(nil)
			}
			n++
			if n%60 == 0 {
				if err := s.pruneAudit(retention); err != nil {
					v := err.Error()
					s.CleanupError.Store(&v)
				} else {
					s.CleanupError.Store(nil)
					s.LastCleanup.Store(time.Now().UnixMilli())
				}
			}
		}
	}
}
func (s *Store) pruneAudit(retention time.Duration) error {
	const keep = "NOT (json_extract(CAST(data AS TEXT),'$.action') LIKE 'pair.switch.%' AND json_extract(CAST(data AS TEXT),'$.result')='requested')"
	if _, err := s.Audi.Exec("DELETE FROM events WHERE id IN (SELECT id FROM events WHERE time<? AND "+keep+" ORDER BY time,id LIMIT 1000)", time.Now().Add(-retention).Unix()); err != nil {
		return err
	}
	_, err := s.Audi.Exec("DELETE FROM events WHERE id IN (SELECT id FROM events WHERE "+keep+" ORDER BY time DESC,id DESC LIMIT 1000 OFFSET ?)", s.MaxEvents)
	return err
}
func (s *Store) LocalEvent(e Event) error {
	raw, _ := json.Marshal(e)
	return s.saveEvent(e, raw, false)
}
func (s *Store) GetEvent(id string) (*Event, error) {
	var raw []byte
	err := s.Audi.QueryRow("SELECT data FROM events WHERE id=?", id).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ev Event
	err = json.Unmarshal(raw, &ev)
	return &ev, err
}
func (s *Store) FinishEvent(ev Event) error {
	raw, _ := json.Marshal(ev)
	return s.saveEvent(ev, raw, true)
}
func (s *Store) Events(limit int, before int64) ([]Event, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	if before == 0 {
		before = time.Now().Unix() + 1
	}
	rows, e := s.Audi.Query("SELECT data FROM events WHERE time<? ORDER BY time DESC,id LIMIT ?", before, limit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var raw []byte
		var v Event
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(raw, &v); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type SnapshotData struct {
	State      model.State       `json:"state"`
	Operations []Operation       `json:"operations"`
	Pending    []json.RawMessage `json:"pending"`
}
type Operation struct {
	RequestHash string `json:"request_hash,omitempty"`
	Actor       string `json:"actor,omitempty"`
	ID          string `json:"id"`
	Hash        string `json:"hash"`
	Revision    uint64 `json:"revision"`
}

type RaftDB struct {
	DB     *sql.DB
	writes atomic.Pointer[RaftLogStats]
}

func OpenRaft(path string) (*RaftDB, error) {
	db, e := OpenDB(path)
	if e != nil {
		return nil, e
	}
	_, e = db.Exec("CREATE TABLE IF NOT EXISTS logs(idx INTEGER PRIMARY KEY, data BLOB NOT NULL); CREATE TABLE IF NOT EXISTS stable(key BLOB PRIMARY KEY, value BLOB NOT NULL)")
	if e != nil {
		db.Close()
		return nil, e
	}
	return &RaftDB{DB: db}, nil
}
func (d *RaftDB) FirstIndex() (uint64, error) {
	var n uint64
	e := d.DB.QueryRow("SELECT coalesce(min(idx),0) FROM logs").Scan(&n)
	return n, e
}
func (d *RaftDB) LastIndex() (uint64, error) {
	var n uint64
	e := d.DB.QueryRow("SELECT coalesce(max(idx),0) FROM logs").Scan(&n)
	return n, e
}
func (d *RaftDB) GetLog(idx uint64, l *raft.Log) error {
	var raw []byte
	e := d.DB.QueryRow("SELECT data FROM logs WHERE idx=?", idx).Scan(&raw)
	if e == sql.ErrNoRows {
		return raft.ErrLogNotFound
	}
	if e != nil {
		return e
	}
	return readRaftLog(idx, raw, l)
}
func (d *RaftDB) StoreLog(l *raft.Log) error { return d.StoreLogs([]*raft.Log{l}) }
func (d *RaftDB) StoreLogs(logs []*raft.Log) error {
	start := time.Now()
	var size int64
	tx, e := d.DB.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, l := range logs {
		raw, e := encodeRaftLog(l)
		if e != nil {
			return e
		}
		size += int64(len(raw))
		if _, e = tx.Exec("INSERT INTO logs(idx,data) VALUES(?,?) ON CONFLICT(idx) DO UPDATE SET data=excluded.data", l.Index, raw); e != nil {
			return e
		}
	}
	if e = tx.Commit(); e == nil {
		d.logWrite(start, size)
	}
	return e
}
func (d *RaftDB) DeleteRange(min, max uint64) error {
	_, e := d.DB.Exec("DELETE FROM logs WHERE idx BETWEEN ? AND ?", min, max)
	return e
}
func (d *RaftDB) Set(k, v []byte) error {
	_, e := d.DB.Exec("INSERT INTO stable(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", k, v)
	return e
}
func (d *RaftDB) Get(k []byte) ([]byte, error) {
	var v []byte
	e := d.DB.QueryRow("SELECT value FROM stable WHERE key=?", k).Scan(&v)
	if e == sql.ErrNoRows {
		return nil, fmt.Errorf("not found")
	}
	return v, e
}
func (d *RaftDB) SetUint64(k []byte, v uint64) error { b, _ := json.Marshal(v); return d.Set(k, b) }
func (d *RaftDB) GetUint64(k []byte) (uint64, error) {
	raw, e := d.Get(k)
	if e != nil {
		return 0, e
	}
	var v uint64
	e = json.Unmarshal(raw, &v)
	return v, e
}
