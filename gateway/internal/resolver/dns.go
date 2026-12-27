// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"encoding/hex"
	"github.com/miekg/dns"
	"strings"
)

func Key(q *dns.Msg, view string) string {
	m := q.Copy()
	m.Id = 0
	b, _ := m.Pack()
	return view + "/" + hex.EncodeToString(b)
}

func Failure(q *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(q, code)
	m.RecursionAvailable = true
	return m
}

func TTL(m *dns.Msg) uint32 {
	if m.Truncated {
		return 0
	}
	ttl := uint32(86400)
	seen := false
	if m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError {
		return 0
	}
	for _, rr := range append(append([]dns.RR{}, m.Answer...), m.Ns...) {
		if rr.Header().Rrtype == dns.TypeOPT {
			continue
		}
		t := rr.Header().Ttl
		if s, ok := rr.(*dns.SOA); ok && s.Minttl < t {
			t = s.Minttl
		}
		if t < ttl {
			ttl = t
		}
		seen = true
	}
	for _, rr := range m.Extra {
		if rr.Header().Rrtype != dns.TypeOPT && rr.Header().Ttl < ttl {
			ttl = rr.Header().Ttl
		}
	}
	if !seen {
		return 0
	}
	return ttl
}

func Age(m *dns.Msg, seconds uint32, stale bool) {
	if stale {
		m.AuthenticatedData = false
	}
	for _, part := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range part {
			h := rr.Header()
			if h.Rrtype == dns.TypeOPT {
				continue
			}
			if stale {
				h.Ttl = 30
			} else if h.Ttl > seconds {
				h.Ttl -= seconds
			} else {
				h.Ttl = 0
			}
		}
	}
}

func Write(w dns.ResponseWriter, q, r *dns.Msg) {
	if strings.HasPrefix(w.RemoteAddr().Network(), "udp") {
		size := uint16(512)
		if opt := q.IsEdns0(); opt != nil && opt.UDPSize() > size {
			size = opt.UDPSize()
			if size > 1232 {
				size = 1232
			}
		}
		r = r.Copy()
		r.Truncate(int(size))
	}
	_ = w.WriteMsg(r)
}
