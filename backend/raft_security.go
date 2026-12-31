// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"hmengine-dns/backend/internal/platform"
)

// 保留首版集群信任根格式。根密钥仅在本进程中签发节点叶证书，不写入数据库。
type raftRoot struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

func makeRaftRoot(password, cluster string) (*raftRoot, error) {
	if e := platform.ValidatePassword(password); e != nil {
		return nil, e
	}
	if cluster == "" {
		return nil, errors.New("Raft 缺少集群标识")
	}
	h := hmac.New(sha256.New, []byte(password))
	_, _ = h.Write([]byte("hmengine-dns/raft-ca/1\x00" + cluster))
	key := ed25519.NewKeyFromSeed(h.Sum(nil))
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "HMengine-DNS Raft CA"}, NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, e := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
	if e != nil {
		return nil, e
	}
	cert, e := x509.ParseCertificate(der)
	if e != nil {
		return nil, e
	}
	return &raftRoot{cert, key}, nil
}

type raftLeaf struct {
	Cluster  string `json:"cluster"`
	Node     string `json:"node"`
	Instance string `json:"instance"`
}

func (ca *raftRoot) issue(id raftLeaf, now time.Time, ttl time.Duration) (tls.Certificate, error) {
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return tls.Certificate{}, e
	}
	serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if e != nil {
		return tls.Certificate{}, e
	}
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "HMengine-DNS Raft"}, DNSNames: []string{"hmengine-dns-raft"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(ttl), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	if !leaf.NotAfter.Before(ca.cert.NotAfter) {
		return tls.Certificate{}, errors.New("Raft 信任根即将到期")
	}
	if id.Node != "" {
		raw, e := json.Marshal(id)
		if e != nil {
			return tls.Certificate{}, e
		}
		leaf.URIs = []*url.URL{{Scheme: "hmengine-raft", Host: "member", Path: "/" + base64.RawURLEncoding.EncodeToString(raw)}}
	}
	der, e := x509.CreateCertificate(rand.Reader, leaf, ca.cert, pub, ca.key)
	if e != nil {
		return tls.Certificate{}, e
	}
	parsed, e := x509.ParseCertificate(der)
	if e != nil {
		return tls.Certificate{}, e
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: priv, Leaf: parsed}, nil
}
func raftTLSConfig(leaf tls.Certificate, primary, previous *raftRoot) *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(primary.cert)
	if previous != nil {
		roots.AddCert(previous.cert)
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "hmengine-dns-raft", RootCAs: roots, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, Certificates: []tls.Certificate{leaf}, SessionTicketsDisabled: true}
}

// 保持兼容互通验证的无实例旧端入口。
func raftTLS(password, cluster string) (*tls.Config, error) {
	root, e := makeRaftRoot(password, cluster)
	if e != nil {
		return nil, e
	}
	leaf, e := root.issue(raftLeaf{}, time.Now(), 30*24*time.Hour)
	if e != nil {
		return nil, e
	}
	return raftTLSConfig(leaf, root, nil), nil
}

const raftPeerPins = "hmengine/peer-instances/1"

type raftSecurity struct {
	b                    *Backend
	self                 raftLeaf
	strict, independent  bool
	keysMu               sync.Mutex
	active, prior        *raftRoot
	until                time.Time
	useOld               bool
	generation           *tls.Config
	renew                time.Time
	renewErr             string
	renewed, renewFailed uint64

	recheck       chan struct{}
	connectionsMu sync.Mutex
	activeConns   map[*raftSecureConn]raftPeerEvidence
	closed        bool
	pinMu         sync.Mutex
	pins          map[string]string

	handshakes, failures, rejected, legacy, oldCount atomic.Uint64
}

func (b *Backend) newClusterStream(advertised net.Addr) (*raftStream, error) {
	b.Links.SetInstance(b.ha.identity.Instance)
	if e := b.validatePeerLinks(); e != nil {
		return nil, e
	}
	sec, err := newRaftSecurity(b)
	if err != nil {
		return nil, err
	}
	b.ha.security = sec
	return listenRaft(b.Config.Cluster.Listen, advertised, nil, sec)
}
func newRaftSecurity(b *Backend) (*raftSecurity, error) {
	cc := b.Config.Cluster
	current, previous, signOld, until := b.Links.Rotation()
	if cc.RaftPasswordFile != "" {
		var e error
		current, e = platform.ResolveSecret("", cc.RaftPasswordFile)
		if e != nil {
			return nil, e
		}
		previous, signOld, until = "", false, time.Time{}
		if cc.RaftPreviousPasswordFile != "" {
			until, e = time.Parse(time.RFC3339, cc.RaftPreviousUntil)
			if e != nil {
				return nil, errors.New("Raft 旧根截止时间无效")
			}
			// 截止后即使旧文件已被移除，重启也只使用新根。
			if time.Now().Before(until) {
				previous, e = platform.ResolveSecret("", cc.RaftPreviousPasswordFile)
				if e != nil {
					return nil, e
				}
				if previous == current {
					return nil, errors.New("Raft 轮换密码不能相同")
				}
				signOld = cc.RaftSignPrevious
			}
		}
	}
	sec := &raftSecurity{b: b, self: raftLeaf{b.Config.ClusterID, b.Config.Name, b.ha.identity.Instance}, strict: cc.RaftRequireIdentity || b.Links.Strict(), independent: cc.RaftPasswordFile != "", useOld: signOld, until: until, recheck: make(chan struct{}, 1), activeConns: map[*raftSecureConn]raftPeerEvidence{}, pins: map[string]string{}}
	var e error
	sec.active, e = makeRaftRoot(current, sec.self.Cluster)
	if e != nil {
		return nil, e
	}
	if previous != "" && time.Now().Before(until) {
		sec.prior, e = makeRaftRoot(previous, sec.self.Cluster)
		if e != nil {
			return nil, e
		}
	} else if signOld {
		return nil, errors.New("Raft 已指定旧凭据签发，但未提供有效的重叠期")
	}
	if raw, err := b.raftDB.Get([]byte(raftPeerPins)); err == nil {
		if json.Unmarshal(raw, &sec.pins) != nil || sec.pins == nil {
			return nil, errors.New("Raft 成员实例记录无效")
		}
		for id, v := range sec.pins {
			if id == "" || !validHAInstance(v) {
				return nil, errors.New("Raft 成员实例格式无效")
			}
		}
	} else if err.Error() != "not found" {
		return nil, err
	}
	_, _, e = sec.certificate(time.Now())
	return sec, e
}

// 一次握手只使用一个不可变配置。双信任期结束后新握手拒绝旧根，已有旧根连接由维护任务排空。
func (s *raftSecurity) certificate(now time.Time) (*tls.Config, bool, error) {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	previous := s.prior
	dropping := previous != nil && !now.Before(s.until)
	if dropping {
		previous = nil
	}
	if !dropping && s.generation != nil && now.Before(s.renew) {
		return s.generation, s.useOld, nil
	}
	signing := s.active
	if s.useOld && previous != nil {
		signing = previous
	}
	leaf, e := signing.issue(s.self, now, s.b.Config.Cluster.RaftCertificateTTL)
	if e != nil {
		s.renewFailed++
		s.renewErr = "Raft 节点证书续期失败"
		if !dropping && s.generation != nil && now.Before(s.generation.Certificates[0].Leaf.NotAfter) {
			return s.generation, s.useOld, nil
		}
		return nil, false, e
	}
	if s.generation != nil {
		s.renewed++
	}
	if dropping {
		s.prior = nil
		s.useOld = false
	}
	s.generation = raftTLSConfig(leaf, s.active, previous)
	s.renew = leaf.Leaf.NotAfter.Add(-s.b.Config.Cluster.RaftRenewBefore)
	s.renewErr = ""
	return s.generation, s.useOld, nil
}
func (s *raftSecurity) watch(done <-chan struct{}) {
	for {
		now := time.Now()
		_, _, _ = s.certificate(now)
		s.drain(false)
		s.keysMu.Lock()
		next := min(time.Minute, time.Until(s.renew))
		if s.prior != nil {
			next = min(next, time.Until(s.until))
		}
		s.keysMu.Unlock()
		select {
		case <-done:
			return
		case <-s.recheck:
		case <-time.After(max(time.Second, next)):
		}
	}
}
func (s *raftSecurity) known(id, instance, address string) bool {
	if id == s.self.Node || instance == s.self.Instance || !validHAInstance(instance) {
		return false
	}
	p, ok := s.b.registered(id)
	if !ok || address != "" && p.Raft != address {
		return false
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	for name, v := range s.pins {
		if name != id && v == instance {
			return false
		}
	}
	if p.InstanceID != "" {
		return p.InstanceID == instance
	}
	return s.pins[id] == "" || s.pins[id] == instance
}
func (s *raftSecurity) retired(id string) bool {
	if s.b.ha.retired.Load() {
		return true
	}
	set := s.b.ha.committed.Load()
	if set == nil {
		return false
	}
	_, member := set.member(id)
	return !member && slices.Contains(set.Removed, id)
}

// 只由经过认证且与已提交成员目录一致的 API 观察推进实例记录。
// 暂时的预登记目录和未审核候选不能更改已有记录。
func (s *raftSecurity) confirmPeer(id, instance string) bool {
	if !s.known(id, instance, "") {
		return false
	}
	if _, ok := s.b.ha.committed.Load().member(id); !ok {
		return true
	}
	s.pinMu.Lock()
	defer s.pinMu.Unlock()
	if s.pins[id] == instance {
		return true
	}
	p, ok := s.b.registered(id)
	if !ok || s.pins[id] != "" && p.InstanceID != instance {
		return false
	}
	old := s.pins[id]
	s.pins[id] = instance
	raw, e := json.Marshal(s.pins)
	if e == nil {
		e = s.b.raftDB.Set([]byte(raftPeerPins), raw)
	}
	if e != nil {
		if old == "" {
			delete(s.pins, id)
		} else {
			s.pins[id] = old
		}
		return false
	}
	return true
}

type raftPeerEvidence struct {
	name, instance                  string
	previous, localPrevious, legacy bool
	until                           time.Time
}

var errRaftIdentity = errors.New("Raft 节点身份、实例或成员资格不符")

func (s *raftSecurity) verifyPeer(state tls.ConnectionState, address string, evidence *raftPeerEvidence) error {
	if len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) < 2 {
		return errRaftIdentity
	}
	chain := state.VerifiedChains[0]
	leaf := chain[0]
	evidence.previous = !bytes.Equal(chain[len(chain)-1].Raw, s.active.cert.Raw)
	if (evidence.previous || evidence.localPrevious) && !time.Now().Before(s.until) {
		return errRaftIdentity
	}
	if leaf.NotAfter.Before(evidence.until) {
		evidence.until = leaf.NotAfter
	}
	if len(leaf.URIs) == 0 {
		if s.strict || s.b.ha.retired.Load() {
			return errRaftIdentity
		}
		if address != "" {
			match := false
			for _, p := range s.b.Config.Cluster.Peers {
				if p.Raft == address && p.ID != s.self.Node && p.InstanceID == "" && !s.retired(p.ID) {
					match = true
					break
				}
			}
			if !match {
				return errRaftIdentity
			}
		}
		evidence.legacy = true
		return nil
	}
	if len(leaf.URIs) != 1 {
		return errRaftIdentity
	}
	u := leaf.URIs[0]
	if u.Scheme != "hmengine-raft" || u.Host != "member" || len(u.Path) < 2 || u.Path[0] != '/' {
		return errRaftIdentity
	}
	raw, e := base64.RawURLEncoding.DecodeString(u.Path[1:])
	if e != nil {
		return errRaftIdentity
	}
	var id raftLeaf
	if json.Unmarshal(raw, &id) != nil || id.Cluster != s.self.Cluster || !s.known(id.Node, id.Instance, address) || s.retired(id.Node) {
		return errRaftIdentity
	}
	evidence.name, evidence.instance = id.Node, id.Instance
	return nil
}
func (s *raftStream) handshakeConfig(address string) (*tls.Config, *raftPeerEvidence, error) {
	if s.security == nil {
		return s.config, nil, nil
	}
	sec := s.security
	template, prior, e := sec.certificate(time.Now())
	if e != nil {
		return nil, nil, e
	}
	cfg := template.Clone()
	evidence := &raftPeerEvidence{localPrevious: prior, until: template.Certificates[0].Leaf.NotAfter}
	cfg.VerifyConnection = func(st tls.ConnectionState) error {
		if e := sec.verifyPeer(st, address, evidence); e != nil {
			sec.rejected.Add(1)
			return e
		}
		return nil
	}
	return cfg, evidence, nil
}

type raftSecureConn struct {
	net.Conn
	owner *raftSecurity
	once  sync.Once
}

func (c *raftSecureConn) Close() error {
	var err error
	c.once.Do(func() {
		c.owner.connectionsMu.Lock()
		delete(c.owner.activeConns, c)
		c.owner.connectionsMu.Unlock()
		err = c.Conn.Close()
	})
	return err
}
func (s *raftStream) track(conn net.Conn, ev *raftPeerEvidence) (net.Conn, error) {
	if s.security == nil {
		return conn, nil
	}
	sec := s.security
	sec.connectionsMu.Lock()
	defer sec.connectionsMu.Unlock()
	if sec.closed || sec.retired(ev.name) || (ev.previous || ev.localPrevious) && !time.Now().Before(sec.until) {
		return nil, errRaftIdentity
	}
	tracked := &raftSecureConn{Conn: conn, owner: sec}
	sec.activeConns[tracked] = *ev
	sec.handshakes.Add(1)
	if ev.legacy {
		sec.legacy.Add(1)
	}
	if ev.previous {
		sec.oldCount.Add(1)
	}
	return tracked, nil
}
func (s *raftSecurity) drain(all bool) {
	now := time.Now()
	s.connectionsMu.Lock()
	if all {
		s.closed = true
	}
	var expired []*raftSecureConn
	for c, ev := range s.activeConns {
		if all || s.retired(ev.name) || ev.name != "" && !s.known(ev.name, ev.instance, "") || !now.Before(ev.until) || (ev.previous || ev.localPrevious) && !now.Before(s.until) {
			expired = append(expired, c)
		}
	}
	s.connectionsMu.Unlock()
	for _, c := range expired {
		_ = c.Close()
	}
}
func (s *raftSecurity) metrics() map[string]any {
	s.keysMu.Lock()
	oldUntil := int64(0)
	count := 1
	if s.prior != nil {
		oldUntil = s.until.Unix()
		count = 2
	}
	data := map[string]any{"require_identity": s.strict, "independent_trust": s.independent, "trust_count": count, "signing_previous": s.useOld, "previous_until": oldUntil, "expires_at": s.generation.Certificates[0].Leaf.NotAfter.Unix(), "renew_at": s.renew.Unix(), "renewals": s.renewed, "renew_failed": s.renewFailed, "last_renew_error": s.renewErr, "handshakes": s.handshakes.Load(), "handshake_failures": s.failures.Load(), "identity_failures": s.rejected.Load(), "legacy_handshakes": s.legacy.Load(), "previous_handshakes": s.oldCount.Load()}
	s.keysMu.Unlock()
	s.connectionsMu.Lock()
	old := 0
	for _, ev := range s.activeConns {
		if ev.previous || ev.localPrevious {
			old++
		}
	}
	data["active_connections"], data["previous_connections"] = len(s.activeConns), old
	s.connectionsMu.Unlock()
	return data
}
