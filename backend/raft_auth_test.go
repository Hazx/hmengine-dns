// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

func TestRaftPasswordAndClusterMutualAuthentication(t *testing.T) {
	s, err := newRaftStream("127.0.0.1:0", nil, testToken, "trusted-cluster")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	accepted := make(chan string, 4)
	go func() {
		for {
			conn, err := s.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				var raw [4]byte
				if _, err := io.ReadFull(conn, raw[:]); err == nil {
					accepted <- string(raw[:])
					_, _ = conn.Write([]byte("pong"))
				}
			}()
		}
	}()
	for _, pair := range [][2]string{{"a-different-password-for-raft", "trusted-cluster"}, {testToken, "another-cluster"}} {
		cfg, err := raftTLS(pair[0], pair[1])
		if err != nil {
			t.Fatal(err)
		}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", s.Addr().String(), cfg)
		if err == nil {
			conn.Close()
			t.Fatal("错误密码或不同集群被接受")
		}
	}
	cfg, err := raftTLS(testToken, "trusted-cluster")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Certificates = nil
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", s.Addr().String(), cfg); err == nil {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		_, _ = conn.Write([]byte("evil"))
		var raw [4]byte
		_, err = io.ReadFull(conn, raw[:])
		conn.Close()
		if err == nil {
			t.Fatal("未提供客户端认证仍取得业务响应")
		}
	}
	// 一个不发送 TLS 握手的连接不能阻塞正常集群连接。
	idle, err := net.Dial("tcp", s.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	client, err := newRaftStream("127.0.0.1:0", nil, testToken, "trusted-cluster")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := client.Dial(raft.ServerAddress(s.Addr().String()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err = conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	var raw [4]byte
	if _, err = io.ReadFull(conn, raw[:]); err != nil || string(raw[:]) != "pong" {
		t.Fatal(err, string(raw[:]))
	}
	select {
	case value := <-accepted:
		if value != "ping" {
			t.Fatal("未认证连接进入 Raft 业务", value)
		}
	case <-time.After(time.Second):
		t.Fatal("正常连接未被接受")
	}
}
