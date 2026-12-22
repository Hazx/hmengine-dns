package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"
	"hmengine-dns/gateway/internal/model"
	"hmengine-dns/gateway/internal/platform"
	"hmengine-dns/gateway/internal/resolver"
)

type Config struct {
	InternalPassword string              `yaml:"internal_password" json:"-"`
	Name             string              `yaml:"name"`
	Listen           string              `yaml:"listen"`
	HTTP             platform.HTTPConfig `yaml:"http"`
	Backends         []platform.Node     `yaml:"backends"`
	Heartbeat        time.Duration       `yaml:"heartbeat_interval"`
	HeartbeatTimeout time.Duration       `yaml:"heartbeat_timeout"`
	QueryTimeout     time.Duration       `yaml:"query_timeout"`
	CacheEntries     int                 `yaml:"cache_entries"`
	CacheMemory      string              `yaml:"cache_memory"`
	MaxInflight      int                 `yaml:"max_inflight"`
	Prefetch         time.Duration       `yaml:"prefetch_before"`
}
type health struct {
	Healthy bool      `json:"healthy"`
	Cluster string    `json:"cluster_id"`
	Version string    `json:"version"`
	Name    string    `json:"name"`
	Error   string    `json:"error,omitempty"`
	Checked time.Time `json:"checked"`
	acl     *queryACL
}
type Gateway struct {
	Config      Config
	Client      *http.Client
	Cache       *Cache
	Metrics     platform.Metrics
	cacheWindow *cacheWindow
	mu          sync.RWMutex
	health      []health
	next        atomic.Uint64
	flights     singleflight.Group
	slots       chan struct{}
	prefetching sync.Map
}

func New(c Config) (*Gateway, error) {
	if c.Name == "" || len(c.Backends) == 0 || len(c.Backends) > 128 {
		return nil, errors.New("必须配置网关名称及 1 至 128 个后端")
	}
	if err := platform.ValidatePassword(c.InternalPassword); err != nil {
		return nil, err
	}
	if e := c.HTTP.Validate(); e != nil {
		return nil, e
	}
	if c.Heartbeat <= 0 {
		c.Heartbeat = 10 * time.Second
	}
	if c.HeartbeatTimeout <= 0 {
		c.HeartbeatTimeout = 2 * time.Second
	}
	if c.QueryTimeout <= 0 {
		c.QueryTimeout = 3 * time.Second
	}
	if c.CacheEntries < 0 {
		return nil, errors.New("cache_entries 必须为非负整数")
	}
	cacheBudget, err := parseCacheMemory(c.CacheMemory)
	if err != nil {
		return nil, err
	}
	if c.MaxInflight <= 0 {
		c.MaxInflight = 4096
	}
	seen := map[string]bool{}
	for _, n := range c.Backends {
		if n.Name == "" || seen[n.Name] || (!strings.HasPrefix(n.URL, "http://") && !strings.HasPrefix(n.URL, "https://")) {
			return nil, errors.New("后端名称、地址或凭据无效")
		}
		seen[n.Name] = true
	}
	g := &Gateway{Config: c, Client: &http.Client{Timeout: c.QueryTimeout, Transport: platform.NewTransport(c.InternalPassword, &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 128, IdleConnTimeout: 60 * time.Second}), CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("不跟随后端重定向") }}, Cache: NewCache(cacheBudget, c.CacheEntries), health: make([]health, len(c.Backends)), slots: make(chan struct{}, c.MaxInflight)}
	g.cacheWindow = newCacheWindow(time.Now())
	return g, nil
}
func (g *Gateway) check(ctx context.Context, n int) {
	node := g.Config.Backends[n]
	ctx, cancel := context.WithTimeout(ctx, g.Config.HeartbeatTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(node.URL, "/")+"/heartbeat", nil)
	var report struct {
		health
		QueryACL *heartbeatACL `json:"query_acl"`
	}
	var reportedACL *queryACL
	resp, e := g.Client.Do(req)
	if e == nil {
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			e = json.NewDecoder(resp.Body).Decode(&report)
			if e == nil && (!report.Healthy || report.Cluster == "" || report.Version == "") {
				e = errors.New("心跳缺少数据归属或版本")
			}
			if e == nil {
				reportedACL, e = report.QueryACL.parse()
			}
		} else {
			e = fmt.Errorf("心跳 HTTP %d", resp.StatusCode)
		}
	}
	h := report.health
	h.Name = node.Name
	h.Checked = time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	old := g.health[n]
	if e == nil {
		h.acl, e = g.installACL(h.Cluster, reportedACL)
	}
	if e != nil {
		h.Healthy = false
		h.Error = e.Error()
		h.Cluster = old.Cluster
		h.Version = old.Version
		h.acl = old.acl
	}
	if h.Healthy && old.Version != "" && (old.Version != h.Version || old.Cluster != h.Cluster) {
		g.Cache.Clear(node.Name, "", "", "")
	}
	g.health[n] = h
}
func (g *Gateway) Heartbeat(ctx context.Context) {
	for {
		var wg sync.WaitGroup
		for n := range g.Config.Backends {
			wg.Add(1)
			go func(n int) { defer wg.Done(); g.check(ctx, n) }(n)
		}
		wg.Wait()
		timer := time.NewTimer(g.Config.Heartbeat)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (g *Gateway) statuses() []health {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]health(nil), g.health...)
}

func (g *Gateway) cached(n int, key string, source netip.Addr, stale bool) (*dns.Msg, bool, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	wantHealthy := !stale
	if h := g.health[n]; h.Healthy != wantHealthy || !h.acl.allows(source) {
		return nil, false, false
	}
	return g.Cache.Get(key, stale)
}

type forwardedReply struct {
	message *dns.Msg
	backend int
	cluster string
}

var errSourceRefused = errors.New("DNS 查询来源不在允许网段内")

func (g *Gateway) Query(ctx context.Context, q *dns.Msg, source string) (*dns.Msg, error) {
	if len(q.Question) != 1 || q.Response || q.Opcode != dns.OpcodeQuery {
		return resolver.Failure(q, dns.RcodeFormatError), nil
	}
	clientIP, err := netip.ParseAddr(source)
	if err != nil {
		return resolver.Failure(q, dns.RcodeRefused), nil
	}
	clientIP = clientIP.Unmap()
	hs := g.statuses()
	healthy := []int{}
	hasHealthy := false
	for n, h := range hs {
		if h.Healthy {
			hasHealthy = true
			if h.acl.allows(clientIP) {
				healthy = append(healthy, n)
			}
		}
	}
	prefix := source + "/" + resolver.Key(q, "")
	keyFor := func(n int) string { return g.Config.Backends[n].Name + "/" + prefix }
	if !hasHealthy {
		hasRules, allowed := false, false
		for n, h := range hs {
			hasRules = hasRules || h.acl != nil
			if !h.acl.allows(clientIP) {
				continue
			}
			allowed = true
			if m, ok, stale := g.cached(n, keyFor(n), clientIP, true); ok {
				g.Metrics.Hits.Add(1)
				if stale {
					g.Metrics.Stale.Add(1)
				}
				m.Id = q.Id
				return m, nil
			}
		}
		if hasRules && !allowed {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		return resolver.Failure(q, dns.RcodeServerFailure), errors.New("所有后端心跳不健康且没有缓存")
	}
	if len(healthy) == 0 {
		return resolver.Failure(q, dns.RcodeRefused), nil
	}
	start := int(g.next.Add(1)-1) % len(healthy)
	for offset := range healthy {
		n := healthy[(start+offset)%len(healthy)]
		key := keyFor(n)
		if m, ok, _ := g.cached(n, key, clientIP, false); ok {
			g.Metrics.Hits.Add(1)
			if g.Config.Prefetch > 0 && resolver.TTL(m) <= uint32(g.Config.Prefetch/time.Second) {
				g.prefetch(n, q, source, key)
			}
			m.Id = q.Id
			return m, nil
		}
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		return resolver.Failure(q, dns.RcodeServerFailure), errors.New("并发请求已达上限")
	}
	ctx, cancel := context.WithTimeout(ctx, g.Config.QueryTimeout)
	defer cancel()
	flight := g.flights.DoChan(prefix, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), g.Config.QueryTimeout)
		defer cancel()
		var last error
		for offset := range healthy {
			n := healthy[(start+offset)%len(healthy)]
			g.mu.RLock()
			current := g.health[n]
			g.mu.RUnlock()
			if !current.Healthy {
				last = errors.New("后端心跳不健康")
				continue
			}
			if !current.acl.allows(clientIP) {
				continue
			}
			m, version, cluster, e := g.forward(ctx, n, q, source)
			if e != nil {
				last = e
				continue
			}
			ttl := resolver.TTL(m)
			g.mu.RLock()
			current = g.health[n]
			if current.Cluster != cluster {
				g.mu.RUnlock()
				last = errors.New("后端解析数据归属已变化")
				continue
			}
			if !current.acl.allows(clientIP) {
				g.mu.RUnlock()
				continue
			}
			if ttl > 0 && current.Healthy && current.Version == version && current.Cluster == cluster {
				now := time.Now()
				g.Cache.Put(keyFor(n), m.Copy(), cacheEntry{now, now.Add(time.Duration(ttl) * time.Second), g.Config.Backends[n].Name, model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype], version})
			}
			g.mu.RUnlock()
			return forwardedReply{message: m, backend: n, cluster: cluster}, nil
		}
		if last == nil {
			last = errSourceRefused
		}
		return nil, last
	})
	select {
	case <-ctx.Done():
		return resolver.Failure(q, dns.RcodeServerFailure), ctx.Err()
	case result := <-flight:
		if errors.Is(result.Err, errSourceRefused) {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		if result.Err != nil {
			return resolver.Failure(q, dns.RcodeServerFailure), result.Err
		}
		reply := result.Val.(forwardedReply)
		g.mu.RLock()
		current := g.health[reply.backend]
		g.mu.RUnlock()
		if current.Cluster != reply.cluster {
			return resolver.Failure(q, dns.RcodeServerFailure), errors.New("后端解析数据归属已变化")
		}
		if !current.acl.allows(clientIP) {
			return resolver.Failure(q, dns.RcodeRefused), nil
		}
		m := reply.message.Copy()
		m.Id = q.Id
		return m, nil
	}
}
func (g *Gateway) prefetch(n int, q *dns.Msg, source, key string) {
	if _, loaded := g.prefetching.LoadOrStore(key, true); loaded {
		return
	}
	select {
	case g.slots <- struct{}{}:
	default:
		g.prefetching.Delete(key)
		return
	}
	q = q.Copy()
	go func() {
		defer func() { <-g.slots; g.prefetching.Delete(key) }()
		ctx, cancel := context.WithTimeout(context.Background(), g.Config.QueryTimeout)
		defer cancel()
		clientIP := platform.IP(source)
		g.mu.RLock()
		current := g.health[n]
		g.mu.RUnlock()
		if !current.Healthy || !current.acl.allows(clientIP) {
			return
		}
		m, version, cluster, e := g.forward(ctx, n, q, source)
		if e != nil {
			return
		}
		ttl := resolver.TTL(m)
		if ttl == 0 {
			return
		}
		g.mu.RLock()
		defer g.mu.RUnlock()
		current = g.health[n]
		if !current.Healthy || current.Version != version || current.Cluster != cluster || !current.acl.allows(clientIP) {
			return
		}
		now := time.Now()
		g.Cache.Put(key, m, cacheEntry{now, now.Add(time.Duration(ttl) * time.Second), g.Config.Backends[n].Name, model.Name(q.Question[0].Name), dns.TypeToString[q.Question[0].Qtype], version})
	}()
}

func (g *Gateway) forward(ctx context.Context, n int, q *dns.Msg, source string) (*dns.Msg, string, string, error) {
	node := g.Config.Backends[n]
	raw, e := q.Pack()
	if e != nil {
		return nil, "", "", e
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(node.URL, "/")+"/api/resolve", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("X-DNS-Client-IP", source)
	g.Metrics.Forwarded.Add(1)
	resp, e := g.Client.Do(req)
	if e != nil {
		return nil, "", "", e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", "", fmt.Errorf("后端 HTTP %d", resp.StatusCode)
	}
	raw, e = io.ReadAll(io.LimitReader(resp.Body, 65536))
	if e != nil {
		return nil, "", "", e
	}
	m := new(dns.Msg)
	if e = m.Unpack(raw); e != nil {
		return nil, "", "", e
	}
	if m.Id != q.Id || !m.Response {
		return nil, "", "", errors.New("后端 DNS 响应无效")
	}
	if m.Rcode == dns.RcodeServerFailure {
		return nil, "", "", fmt.Errorf("后端返回 %s", dns.RcodeToString[m.Rcode])
	}
	return m, resp.Header.Get("X-DNS-Version"), resp.Header.Get("X-DNS-Cluster"), nil
}
func (g *Gateway) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	start := time.Now()
	g.Metrics.Requests.Add(1)
	g.Metrics.Inflight.Add(1)
	defer g.Metrics.Inflight.Add(-1)
	defer g.Metrics.Observe(start)
	source := platform.IP(w.RemoteAddr().String())
	m, e := g.Query(context.Background(), q, source.String())
	if e != nil {
		g.Metrics.Errors.Add(1)
	}
	resolver.Write(w, q, m)
}
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	wrap := platform.NewAuth(g.Config.InternalPassword, g.Config.HTTP.AllowedCIDRs).Wrap
	mux.HandleFunc("GET /api/status", wrap(func(w http.ResponseWriter, r *http.Request) {
		status := g.Cache.stats()
		status["name"] = g.Config.Name
		status["version"] = Version
		status["backends"] = g.statuses()
		platform.JSON(w, 200, status)
	}))
	mux.HandleFunc("GET /api/metrics", wrap(func(w http.ResponseWriter, r *http.Request) {
		metrics := g.Metrics.Snapshot()
		metrics["cache_window"] = g.cacheWindowSnapshot()
		for key, value := range g.Cache.stats() {
			metrics[key] = value
		}
		platform.JSON(w, 200, metrics)
	}))
	mux.HandleFunc("GET /api/cache", wrap(func(w http.ResponseWriter, r *http.Request) {
		platform.JSON(w, 200, g.Cache.List(r.URL.Query().Get("name")))
	}))
	mux.HandleFunc("POST /api/cache/clear", wrap(func(w http.ResponseWriter, r *http.Request) {
		var filter struct {
			Backend string `json:"backend"`
			Name    string `json:"name"`
			Zone    string `json:"zone"`
			Type    string `json:"type"`
		}
		if e := platform.Decode(w, r, &filter); e != nil {
			platform.Error(w, 400, e)
			return
		}
		platform.JSON(w, 200, map[string]int{"cleared": g.Cache.Clear(filter.Backend, filter.Name, filter.Zone, filter.Type)})
	}))
	return mux
}
func main() {
	path := flag.String("config", "config.yaml", "网关配置文件")
	versionOnly := flag.Bool("version", false, "显示程序版本并退出")
	flag.Parse()
	if *versionOnly {
		fmt.Printf("HMengine-DNS gateway %s\n", Version)
		return
	}
	c := Config{
		Listen: "0.0.0.0:53", Prefetch: 5 * time.Second,
		HTTP: platform.HTTPConfig{Listen: "0.0.0.0:8054", AllowedCIDRs: []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "::1/128", "fc00::/7"}},
	}
	if e := platform.Load(*path, &c); e != nil {
		log.Fatal(e)
	}
	g, e := New(c)
	if e != nil {
		log.Fatal(e)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go g.Heartbeat(ctx)
	go g.collectCacheWindow(ctx)
	server, e := platform.Serve(c.HTTP, g.Handler())
	if e != nil {
		log.Fatal(e)
	}
	errs := make(chan error, 2)
	servers := []*dns.Server{}
	for _, network := range []string{"udp", "tcp"} {
		s := &dns.Server{Addr: c.Listen, Net: network, Handler: g, UDPSize: 1232, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
		servers = append(servers, s)
		go func() { errs <- s.ListenAndServe() }()
	}
	log.Printf("网关 %s 已启动，版本 %s", c.Name, Version)
	select {
	case <-ctx.Done():
	case e := <-errs:
		log.Printf("DNS 监听失败: %v", e)
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server.Shutdown(shutdown)
	for _, s := range servers {
		s.ShutdownContext(shutdown)
	}
}
