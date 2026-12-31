// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package platform

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type trustSet struct {
	server, client *tls.Certificate
	roots          *x509.CertPool
}
type certificates struct {
	current   atomic.Pointer[trustSet]
	due       atomic.Int64
	failed    atomic.Bool
	cert, key string
}

func readPair(cert, key string) (*tls.Certificate, error) {
	if cert == "" && key == "" {
		return nil, nil
	}
	crt, e := tls.LoadX509KeyPair(cert, key)
	if e != nil {
		return nil, errors.New("无法加载匹配的证书和私钥")
	}
	crt.Leaf, e = x509.ParseCertificate(crt.Certificate[0])
	if e != nil || time.Now().Before(crt.Leaf.NotBefore) || !time.Now().Before(crt.Leaf.NotAfter) {
		return nil, errors.New("证书格式或有效期无效")
	}
	return &crt, nil
}

// 仅信任由本机配置的 CA 签发并按组件和节点命名的业务证书。Web 会话不共用此条件。
func certIdentity(cert *x509.Certificate, id LinkIdentity) bool {
	if id.Name == "" || id.Component == "" {
		return false
	}
	expected := "spiffe://hmengine-dns/" + id.Component + "/" + url.PathEscape(id.Name)
	count, ok := 0, false
	for _, u := range cert.URIs {
		if u.Scheme == "spiffe" && u.Host == "hmengine-dns" {
			count++
			ok = u.String() == expected
		}
	}
	return count == 1 && ok
}
func (l *Links) readTrust() (*trustSet, error) {
	a := l.cfg.Authentication
	c := &l.runtime.certs
	set := &trustSet{}
	var e error
	if a.CAFile != "" {
		raw, err := os.ReadFile(a.CAFile)
		if err != nil {
			return nil, errors.New("无法读取内部 CA")
		}
		set.roots = x509.NewCertPool()
		if !set.roots.AppendCertsFromPEM(raw) {
			return nil, errors.New("内部 CA 无有效证书")
		}
	}
	if set.server, e = readPair(c.cert, c.key); e != nil {
		return nil, e
	}
	if set.client, e = readPair(a.ClientCert, a.ClientKey); e != nil {
		return nil, e
	}
	if l.Strict() {
		if set.client == nil || !certIdentity(set.client.Leaf, l.id) {
			return nil, errors.New("增强模式要求客户端证书含匹配本机组件和名称的 URI SAN")
		}
		if l.id.Component != "controller" && (set.server == nil || !certIdentity(set.server.Leaf, l.id)) {
			return nil, errors.New("增强模式要求服务端证书含匹配本机组件和名称的 URI SAN")
		}
	}
	return set, nil
}

// 按需复读同一组证书；轮换失败不发布半套配置，已过期证书仍由 TLS 正常拒绝。
func (l *Links) trust() *trustSet {
	c := &l.runtime.certs
	if due := c.due.Load(); due > 0 && time.Now().UnixNano() >= due && c.due.CompareAndSwap(due, -1) {
		fresh, err := l.readTrust()
		if err == nil {
			prev := c.current.Swap(fresh)
			if prev != nil && !sameMaterial(prev, fresh) {
				l.dropOldTransport()
			}
		}
		c.failed.Store(err != nil)
		c.due.Store(time.Now().Add(l.cfg.Authentication.ReloadInterval).UnixNano())
	}
	return c.current.Load()
}
func sameMaterial(a, b *trustSet) bool {
	same := func(a, b *tls.Certificate) bool {
		if a == nil || b == nil {
			return a == b
		}
		if len(a.Certificate) != len(b.Certificate) {
			return false
		}
		for i, der := range a.Certificate {
			if !bytes.Equal(der, b.Certificate[i]) {
				return false
			}
		}
		return true
	}
	return same(a.client, b.client) && same(a.server, b.server) && (a.roots == b.roots || a.roots != nil && b.roots != nil && a.roots.Equal(b.roots))
}
func (l *Links) inboundTLS(defaults *tls.Config) *tls.Config {
	if l.runtime.certs.current.Load() == nil {
		return defaults
	}
	base := defaults.Clone()
	base.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		current := l.trust()
		if current.server == nil {
			return nil, errors.New("没有 HTTPS 服务端证书")
		}
		config := defaults.Clone()
		config.Certificates = []tls.Certificate{*current.server}
		if l.cfg.Authentication.RequireClientCert && l.id.Component != "controller" {
			config.ClientAuth = tls.RequireAndVerifyClientCert
			config.ClientCAs = current.roots
			config.SessionTicketsDisabled = true
		}
		return config, nil
	}
	return base
}
func (l *Links) trustConfig(h *HTTPConfig) error {
	a := l.cfg.Authentication
	if a.RequireTLS && h.Cert == "" && l.id.Component != "controller" {
		return errors.New("启用强制 TLS 后必须配置 API 证书")
	}
	if a.RequireClientCert && (a.CAFile == "" || a.ClientCert == "") {
		return errors.New("双向 TLS 必须配置 CA 和客户端证书")
	}
	if l.Strict() && strings.TrimSpace(l.id.Name) == "" {
		return errors.New("增强身份认证必须配置节点名称")
	}
	c := &l.runtime.certs
	c.cert, c.key = h.Cert, h.Key
	set, e := l.readTrust()
	if e != nil {
		return e
	}
	c.current.Store(set)
	if h.Cert != "" || a.CAFile != "" || a.ClientCert != "" {
		c.due.Store(time.Now().Add(a.ReloadInterval).UnixNano())
	}
	h.links = l
	return nil
}
