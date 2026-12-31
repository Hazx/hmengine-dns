// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

package resolver

import (
	"encoding/binary"
	"github.com/miekg/dns"
	"hash/maphash"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// 常见查询只编码语义字段。带扩展选项或附加数据的查询使用完整线格式隔离。
func Key(q *dns.Msg, view string) string {
	opt := q.IsEdns0()
	if len(q.Question) == 1 && len(q.Answer) == 0 && len(q.Ns) == 0 && (len(q.Extra) == 0 || len(q.Extra) == 1 && opt != nil && len(opt.Option) == 0) {
		a := q.Question[0]
		k := make([]byte, 0, len(view)+len(a.Name)+16)
		k = append(k, view...)
		k = append(k, 0, 1)
		k = binary.BigEndian.AppendUint16(k, a.Qtype)
		k = binary.BigEndian.AppendUint16(k, a.Qclass)
		var flags byte
		if q.RecursionDesired {
			flags |= 1
		}
		if q.CheckingDisabled {
			flags |= 2
		}
		if q.AuthenticatedData {
			flags |= 4
		}
		if q.Truncated {
			flags |= 8
		}
		k = append(k, flags)
		if opt != nil {
			k = append(k, 1)
			k = binary.BigEndian.AppendUint16(k, opt.UDPSize())
			k = binary.BigEndian.AppendUint32(k, opt.Hdr.Ttl)
		} else {
			k = append(k, 0)
		}
		for i := 0; i < len(a.Name); i++ {
			b := a.Name[i]
			if b >= 'A' && b <= 'Z' {
				b += 32
			}
			k = append(k, b)
		}
		return string(k)
	}
	m := q.Copy()
	m.Id = 0
	b, err := m.Pack()
	if err != nil {
		return view + "\x00\x03" + q.String()
	}
	return view + "\x00\x02" + string(b)
}
func Cacheable(q *dns.Msg) bool {
	o := q.IsEdns0()
	return !q.Truncated && len(q.Answer) == 0 && len(q.Ns) == 0 && (len(q.Extra) == 0 || len(q.Extra) == 1 && o != nil && len(o.Option) == 0 && o.Version() == 0)
}
func RequestError(q *dns.Msg) int {
	if q.Response || q.Opcode != dns.OpcodeQuery || len(q.Question) != 1 || q.Truncated {
		return dns.RcodeFormatError
	}
	var opt *dns.OPT
	for _, v := range q.Extra {
		if rr, ok := v.(*dns.OPT); ok {
			if opt != nil || rr.Hdr.Name != "." || rr.ExtendedRcode() != 0 {
				return dns.RcodeFormatError
			}
			opt = rr
		}
	}
	if opt != nil && opt.Version() != 0 {
		return dns.RcodeBadVers
	}
	if q.Question[0].Qclass != dns.ClassINET {
		return dns.RcodeRefused
	}
	return 0
}
func StripOPT(m *dns.Msg) {
	if m == nil {
		return
	}
	n := 0
	for _, rr := range m.Extra {
		if rr.Header().Rrtype != dns.TypeOPT {
			m.Extra[n] = rr
			n++
		}
	}
	m.Extra = m.Extra[:n]
}

// OPT 仅描述当前事务。上游 COOKIE、ECS、填充等不可在不同查询之间重放。
func Finalize(q, m *dns.Msg) *dns.Msg {
	if m == nil {
		return m
	}
	m.Id = q.Id
	if len(q.Question) == 1 {
		m.Question = []dns.Question{q.Question[0]}
	}
	StripOPT(m)
	if o := q.IsEdns0(); o != nil {
		m.SetEdns0(1232, o.Do())
		m.IsEdns0().SetExtendedRcode(uint16(m.Rcode))
	} else if m.Rcode > 15 {
		m.Rcode = dns.RcodeServerFailure
	}
	return m
}
func UpstreamQuery(q *dns.Msg) *dns.Msg {
	m := q.Copy()
	if opt := m.IsEdns0(); opt != nil {
		opt.SetUDPSize(min(1232, max(512, opt.UDPSize())))
	}
	return m
}
func Failure(q *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(q, code)
	m.RecursionAvailable = true
	return Finalize(q, m)
}
func TTL(m *dns.Msg) uint32 {
	if m == nil || m.Truncated || m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError {
		return 0
	}
	ttl := uint32(86400)
	positive := false
	for _, rr := range m.Answer {
		h := rr.Header()
		ttl = min(ttl, h.Ttl)
		if len(m.Question) == 1 && (h.Rrtype == m.Question[0].Qtype || m.Question[0].Qtype == dns.TypeANY) {
			positive = true
		}
	}
	if positive && m.Rcode == dns.RcodeSuccess {
		return ttl
	}
	for _, rr := range m.Ns {
		if a, ok := rr.(*dns.SOA); ok {
			return min(ttl, a.Hdr.Ttl, a.Minttl)
		}
	}
	return 0
}
func Age(m *dns.Msg, seconds uint32, stale bool) {
	if stale {
		m.AuthenticatedData = false
	}
	for i, part := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		n := 0
		for _, rr := range part {
			h := rr.Header()
			if h.Rrtype == dns.TypeOPT {
				part[n] = rr
				n++
				continue
			}
			if (i == 2 || i == 1 && h.Rrtype != dns.TypeSOA) && h.Ttl <= seconds {
				continue
			}
			if stale {
				h.Ttl = 30
			} else {
				h.Ttl -= min(h.Ttl, seconds)
			}
			part[n] = rr
			n++
		}
		if i == 1 {
			m.Ns = part[:n]
		}
		if i == 2 {
			m.Extra = part[:n]
		}
	}
}
func UniformTTL(m *dns.Msg) {
	// CNAME 链末端的 NODATA 也按负应答收窄 SOA TTL。
	negative := m.Rcode == dns.RcodeNameError
	if m.Rcode == dns.RcodeSuccess && len(m.Ns) > 0 && len(m.Question) == 1 {
		negative = true
		typ := m.Question[0].Qtype
		for _, rr := range m.Answer {
			if rr.Header().Rrtype == typ || typ == dns.TypeANY {
				negative = false
				break
			}
		}
	}
	if negative {
		for _, rr := range m.Ns {
			if soa, ok := rr.(*dns.SOA); ok {
				soa.Hdr.Ttl = min(soa.Hdr.Ttl, soa.Minttl)
			}
		}
	}
	if len(m.Answer) < 2 {
		return
	}
	type key struct {
		name       string
		typ, class uint16
	}
	vals := map[key]uint32{}
	for _, rr := range m.Answer {
		h := rr.Header()
		k := key{strings.ToLower(h.Name), h.Rrtype, h.Class}
		if t, ok := vals[k]; !ok || h.Ttl < t {
			vals[k] = h.Ttl
		}
	}
	for _, rr := range m.Answer {
		h := rr.Header()
		h.Ttl = vals[key{strings.ToLower(h.Name), h.Rrtype, h.Class}]
	}
}
func Cap(m *dns.Msg, until int64) {
	if until == 0 {
		return
	}
	n := max(int64(0), until-time.Now().Unix())
	for _, section := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range section {
			h := rr.Header()
			if h.Rrtype != dns.TypeOPT && int64(h.Ttl) > n {
				h.Ttl = uint32(n)
			}
		}
	}
}

var orderSeed = maphash.MakeSeed()

type cursorShard struct {
	mu      sync.Mutex
	cursors map[string]uint64
}
type Orderer struct{ bins [64]cursorShard }

func (o *Orderer) next(key string) uint64 {
	b := &o.bins[maphash.String(orderSeed, key)%64]
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cursors == nil {
		b.cursors = make(map[string]uint64)
	}
	v, ok := b.cursors[key]
	if !ok && len(b.cursors) >= 2048 {
		for old := range b.cursors {
			delete(b.cursors, old)
			break
		}
	}
	b.cursors[key] = v + 1
	return v
}

func (o *Orderer) Apply(m *dns.Msg, mode, key, owner, client string) {
	if mode == "" || m == nil || len(m.Question) != 1 {
		return
	}
	typ := m.Question[0].Qtype
	if typ != dns.TypeA && typ != dns.TypeAAAA {
		return
	}
	var pos []int
	for i, rr := range m.Answer {
		h := rr.Header()
		if h.Rrtype == typ && strings.EqualFold(h.Name, owner) {
			pos = append(pos, i)
		}
	}
	if len(pos) < 2 {
		return
	}
	n := uint64(len(pos))
	var start uint64
	switch mode {
	case "rotate":
		start = o.next(key) % n
	case "random":
		rand.Shuffle(len(pos), func(i, j int) { m.Answer[pos[i]], m.Answer[pos[j]] = m.Answer[pos[j]], m.Answer[pos[i]] })
		return
	case "source":
		// 稳定的分配不依赖进程随机种子。
		var h uint64 = 14695981039346656037
		for _, b := range []byte(key + "/" + client) {
			h = (h ^ uint64(b)) * 1099511628211
		}
		start = h % n
	default:
		return
	}
	if start != 0 {
		saved := make([]dns.RR, n)
		for i, p := range pos {
			saved[i] = m.Answer[p]
		}
		for i, p := range pos {
			m.Answer[p] = saved[(uint64(i)+start)%n]
		}
	}
}
func Write(w dns.ResponseWriter, q, r *dns.Msg) {
	if r == nil {
		r = Failure(q, dns.RcodeServerFailure)
	} else {
		r = Finalize(q, r.Copy())
	}
	size := dns.MaxMsgSize
	if strings.HasPrefix(w.RemoteAddr().Network(), "udp") {
		size = 512
		if opt := q.IsEdns0(); opt != nil {
			size = min(1232, max(size, int(opt.UDPSize())))
		}
	}
	r.Truncate(size)
	if r.Len() > size {
		r = Failure(q, dns.RcodeServerFailure)
	}
	_ = w.WriteMsg(r)
}
