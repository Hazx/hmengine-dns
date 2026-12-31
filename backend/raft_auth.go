// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/raft"
)

type raftStream struct {
	net.Listener
	advertised net.Addr
	config     *tls.Config
	security   *raftSecurity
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
	return listenRaft(listen, advertised, cfg, nil)
}
func listenRaft(listen string, advertised net.Addr, cfg *tls.Config, security *raftSecurity) (*raftStream, error) {
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	if advertised == nil {
		advertised = listener.Addr()
	}
	s := &raftStream{Listener: listener, advertised: advertised, config: cfg, security: security, ready: make(chan net.Conn, 32), done: make(chan struct{})}
	s.wg.Add(1)
	go s.acceptLoop()
	if s.security != nil {
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.security.watch(s.done) }()
	}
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
			cfg, verify, e := s.handshakeConfig("")
			if e != nil {
				conn.Close()
				return
			}
			tlsConn := tls.Server(conn, cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := tlsConn.HandshakeContext(ctx)
			cancel()
			if err != nil {
				if s.security != nil {
					s.security.failures.Add(1)
				}
				_ = conn.Close()
				return
			}
			accepted, e := s.track(tlsConn, verify)
			if e != nil {
				tlsConn.Close()
				return
			}
			select {
			case s.ready <- accepted:
			case <-s.done:
				_ = accepted.Close()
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
	cfg, verify, err := s.handshakeConfig(string(address))
	if err != nil {
		return nil, err
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: timeout}, "tcp", string(address), cfg)
	if err != nil {
		if s.security != nil {
			s.security.failures.Add(1)
		}
		return nil, err
	}
	tracked, e := s.track(conn, verify)
	if e != nil {
		conn.Close()
		return nil, e
	}
	return tracked, nil
}
func (s *raftStream) Close() error {
	s.once.Do(func() {
		close(s.done)
		_ = s.Listener.Close()
		s.wg.Wait()
		if s.security != nil {
			s.security.drain(true)
		}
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
