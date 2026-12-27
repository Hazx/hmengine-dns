// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/raft"
	"hmengine-dns/backend/internal/platform"
)

// 相同内部密码和 cluster_id 建立集群专属信任根；节点叶证书临时生成。
// TLS 使用标准证书链及双向证书验证，不关闭证书校验。
func raftTLS(password, cluster string) (*tls.Config, error) {
	if err := platform.ValidatePassword(password); err != nil {
		return nil, err
	}
	if cluster == "" {
		return nil, errors.New("Raft 缺少集群标识")
	}
	h := hmac.New(sha256.New, []byte(password))
	_, _ = h.Write([]byte("hmengine-dns/raft-ca/1\x00" + cluster))
	caKey := ed25519.NewKeyFromSeed(h.Sum(nil))
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "HMengine-DNS Raft CA"}, NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if err != nil {
		return nil, err
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	leaf := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "HMengine-DNS Raft"}, DNSNames: []string{"hmengine-dns-raft"}, NotBefore: now.Add(-time.Hour), NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, public, caKey)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "hmengine-dns-raft", RootCAs: pool, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, Certificates: []tls.Certificate{{Certificate: [][]byte{cert, der}, PrivateKey: private}}}, nil
}

type raftStream struct {
	net.Listener
	advertised net.Addr
	config     *tls.Config
	ready      chan net.Conn
	done       chan struct{}
	once       sync.Once
	wg         sync.WaitGroup
}

func newRaftStream(listen string, advertised net.Addr, password, cluster string) (*raftStream, error) {
	cfg, err := raftTLS(password, cluster)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	if advertised == nil {
		advertised = listener.Addr()
	}
	s := &raftStream{Listener: listener, advertised: advertised, config: cfg, ready: make(chan net.Conn, 32), done: make(chan struct{})}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}
func (s *raftStream) Addr() net.Addr { return s.advertised }
func (s *raftStream) acceptLoop() {
	defer s.wg.Done()
	slots := make(chan struct{}, 32)
	for {
		conn, err := s.Listener.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		select {
		case slots <- struct{}{}:
		case <-s.done:
			_ = conn.Close()
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-slots }()
			tlsConn := tls.Server(conn, s.config)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := tlsConn.HandshakeContext(ctx)
			cancel()
			if err != nil {
				_ = conn.Close()
				return
			}
			select {
			case s.ready <- tlsConn:
			case <-s.done:
				_ = tlsConn.Close()
			}
		}()
	}
}
func (s *raftStream) Accept() (net.Conn, error) {
	select {
	case conn := <-s.ready:
		return conn, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}
func (s *raftStream) Dial(address raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	select {
	case <-s.done:
		return nil, net.ErrClosed
	default:
	}
	return tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", string(address), s.config)
}
func (s *raftStream) Close() error {
	s.once.Do(func() {
		close(s.done)
		_ = s.Listener.Close()
		s.wg.Wait()
		for {
			select {
			case conn := <-s.ready:
				_ = conn.Close()
			default:
				return
			}
		}
	})
	return nil
}

var _ raft.StreamLayer = (*raftStream)(nil)
