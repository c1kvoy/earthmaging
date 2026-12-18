// loadgen — генератор нагрузки: регистрирует и логинит пользователей,
// затем создаёт заказы с заданным RPS и параллельно опрашивает GET /images.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

type result struct {
	op      string
	latency time.Duration
	code    int // 0 — сетевая ошибка / таймаут
	ok      bool
}

type stats struct {
	mu      sync.Mutex
	results []result
}

func (s *stats) add(r result) {
	s.mu.Lock()
	s.results = append(s.results, r)
	s.mu.Unlock()
}

type user struct {
	login string
	token string
}

type client struct {
	target string
	http   *http.Client
}

func main() {
	users := flag.Int("users", 20, "number of virtual users")
	rps := flag.Float64("rps", 20, "POST /images requests per second")
	pollRPS := flag.Float64("poll-rps", -1, "GET /images requests per second (default: same as -rps)")
	duration := flag.Duration("duration", 60*time.Second, "load duration")
	target := flag.String("target", "http://localhost:8080", "api base URL")
	timeout := flag.Duration("timeout", 10*time.Second, "per-request timeout")
	maxInflight := flag.Int("max-inflight", 2000, "max concurrent requests (excess counted as dropped)")
	flag.Parse()
	if *pollRPS < 0 {
		*pollRPS = *rps
	}
	if *users <= 0 || *rps <= 0 || *duration <= 0 {
		fmt.Fprintln(os.Stderr, "users, rps and duration must be positive")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c := &client{
		target: strings.TrimRight(*target, "/"),
		http: &http.Client{
			Timeout: *timeout,
			Transport: &http.Transport{
				MaxIdleConns:        *maxInflight,
				MaxIdleConnsPerHost: *maxInflight,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}

	st, setup := &stats{}, &stats{}
	fmt.Printf("target=%s users=%d rps=%.1f poll-rps=%.1f duration=%s\n", c.target, *users, *rps, *pollRPS, *duration)

	setupStart := time.Now()
	vus, err := c.setupUsers(ctx, *users, setup)
	if err != nil {
		fmt.Fprintln(os.Stderr, "setup failed:", err)
		os.Exit(1)
	}
	fmt.Printf("setup: %d users registered and logged in in %s\n", len(vus), time.Since(setupStart).Round(time.Millisecond))

	runCtx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()

	sem := make(chan struct{}, *maxInflight)
	var wg sync.WaitGroup
	var dropped sync.Map
	fire := func(op string, f func() result) {
		select {
		case sem <- struct{}{}:
		default:
			v, _ := dropped.LoadOrStore(op, new(int))
			st.mu.Lock()
			*v.(*int)++
			st.mu.Unlock()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			st.add(f())
		}()
	}

	runStart := time.Now()
	var schedWG sync.WaitGroup
	schedule := func(rate float64, op string, f func() result) {
		if rate <= 0 {
			return
		}
		schedWG.Add(1)
		go func() {
			defer schedWG.Done()
			t := time.NewTicker(time.Duration(float64(time.Second) / rate))
			defer t.Stop()
			for {
				select {
				case <-runCtx.Done():
					return
				case <-t.C:
					fire(op, f)
				}
			}
		}()
	}
	schedule(*rps, "POST /images", func() result { return c.createOrder(vus[rand.IntN(len(vus))]) })
	schedule(*pollRPS, "GET /images", func() result { return c.listOrders(vus[rand.IntN(len(vus))]) })

	progress := time.NewTicker(5 * time.Second)
	go func() {
		for {
			select {
			case <-runCtx.Done():
				return
			case <-progress.C:
				st.mu.Lock()
				n := len(st.results)
				st.mu.Unlock()
				fmt.Printf("  ... %s elapsed, %d requests done\n", time.Since(runStart).Round(time.Second), n)
			}
		}
	}()

	schedWG.Wait()
	progress.Stop()
	wg.Wait()
	elapsed := time.Since(runStart)

	printTable("setup (bcrypt, not included in totals)", setup, false)
	report(st, elapsed, &dropped)
	statusSummary(c, vus)
}

func (c *client) setupUsers(ctx context.Context, n int, st *stats) ([]user, error) {
	prefix := fmt.Sprintf("lg%d", time.Now().UnixNano()%1_000_000_000)
	vus := make([]user, n)
	errs := make([]error, n)
	sem := make(chan struct{}, 16) // bcrypt дорогой — не душим api на этапе подготовки
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				errs[i] = ctx.Err()
				return
			}
			login := fmt.Sprintf("%s_%d", prefix, i)
			creds := map[string]string{"login": login, "password": "loadgen-pass"}
			r, _ := c.do("POST /register", http.MethodPost, "/register", "", creds, nil)
			st.add(r)
			if !r.ok {
				errs[i] = fmt.Errorf("register %s: code %d", login, r.code)
				return
			}
			var tok struct {
				Token string `json:"token"`
			}
			r, _ = c.do("POST /login", http.MethodPost, "/login", "", creds, &tok)
			st.add(r)
			if !r.ok {
				errs[i] = fmt.Errorf("login %s: code %d", login, r.code)
				return
			}
			vus[i] = user{login: login, token: tok.Token}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return vus, nil
}

var areas = []string{"Байконур", "Плесецк", "Восточный", "Камчатка", "Эльбрус", "Байкал", "Москва", "Мурманск"}

func (c *client) createOrder(u user) result {
	body := map[string]any{
		"area_name":    areas[rand.IntN(len(areas))],
		"lat":          rand.Float64()*180 - 90,
		"lon":          rand.Float64()*360 - 180,
		"resolution_m": 0.3 + rand.Float64()*29.7,
	}
	r, _ := c.do("POST /images", http.MethodPost, "/images", u.token, body, nil)
	return r
}

func (c *client) listOrders(u user) result {
	r, _ := c.do("GET /images", http.MethodGet, "/images", u.token, nil, nil)
	return r
}

func (c *client) do(op, method, path, token string, body any, out any) (result, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.target+path, rd)
	if err != nil {
		return result{op: op}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return result{op: op, latency: time.Since(start)}, err
	}
	defer resp.Body.Close()
	if out != nil {
		err = json.NewDecoder(resp.Body).Decode(out)
	} else {
		_, err = io.Copy(io.Discard, resp.Body)
	}
	lat := time.Since(start)
	return result{op: op, latency: lat, code: resp.StatusCode, ok: resp.StatusCode < 400 && err == nil}, err
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

// printTable печатает перцентили по операциям и возвращает все задержки и коды ошибок.
func printTable(title string, st *stats, withTotal bool) (all []time.Duration, total, totalErr int, codes map[int]int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	codes = map[int]int{}
	byOp := map[string][]result{}
	for _, r := range st.results {
		byOp[r.op] = append(byOp[r.op], r)
	}
	ops := make([]string, 0, len(byOp))
	for op := range byOp {
		ops = append(ops, op)
	}
	sort.Strings(ops)

	fmt.Printf("\n=== %s ===\n", title)
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "operation\trequests\terrors\tp50\tp95\tp99\tmax\t")
	for _, op := range ops {
		rs := byOp[op]
		lats := make([]time.Duration, len(rs))
		errs := 0
		for i, r := range rs {
			lats[i] = r.latency
			if !r.ok {
				errs++
				codes[r.code]++
			}
		}
		slices.Sort(lats)
		all = append(all, lats...)
		total += len(rs)
		totalErr += errs
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%s\t%s\t%s\t\n", op, len(rs), errs,
			fmtDur(percentile(lats, .50)), fmtDur(percentile(lats, .95)),
			fmtDur(percentile(lats, .99)), fmtDur(lats[len(lats)-1]))
	}
	slices.Sort(all)
	if withTotal && len(all) > 0 {
		fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%s\t%s\t%s\t%s\t\n", total, totalErr,
			fmtDur(percentile(all, .50)), fmtDur(percentile(all, .95)),
			fmtDur(percentile(all, .99)), fmtDur(all[len(all)-1]))
	}
	tw.Flush()
	return all, total, totalErr, codes
}

func report(st *stats, elapsed time.Duration, dropped *sync.Map) {
	all, total, totalErr, codes := printTable(fmt.Sprintf("load phase %s", elapsed.Round(time.Millisecond)), st, true)
	if total == 0 {
		fmt.Println("no requests were made")
		return
	}

	fmt.Printf("\ntotal requests: %d\nerrors:         %d (%.2f%%)\n", total, totalErr, 100*float64(totalErr)/float64(total))
	fmt.Printf("throughput:     %.1f req/s\n", float64(total)/elapsed.Seconds())
	fmt.Printf("latency:        p50=%s p95=%s p99=%s\n", fmtDur(percentile(all, .50)), fmtDur(percentile(all, .95)), fmtDur(percentile(all, .99)))
	if len(codes) > 0 {
		fmt.Print("error codes:    ")
		for code, n := range codes {
			label := fmt.Sprint(code)
			if code == 0 {
				label = "network/timeout"
			}
			fmt.Printf("%s=%d ", label, n)
		}
		fmt.Println()
	}
	st.mu.Lock()
	dropped.Range(func(k, v any) bool {
		fmt.Printf("dropped (max-inflight reached) %s: %d\n", k, *v.(*int))
		return true
	})
	st.mu.Unlock()
}

// statusSummary показывает, сколько заказов в каком статусе на момент окончания нагрузки.
func statusSummary(c *client, vus []user) {
	counts := map[string]int{}
	for _, u := range vus {
		var orders []struct {
			Status string `json:"status"`
		}
		if r, _ := c.do("GET /images", http.MethodGet, "/images", u.token, nil, &orders); !r.ok {
			continue
		}
		for _, o := range orders {
			counts[o.Status]++
		}
	}
	fmt.Print("\norder statuses: ")
	for _, s := range []string{"ordered", "planned", "capturing", "processing", "ready", "failed"} {
		fmt.Printf("%s=%d ", s, counts[s])
	}
	fmt.Println()
}

func fmtDur(d time.Duration) string {
	switch {
	case d >= time.Second:
		return fmt.Sprintf("%.2fs", d.Seconds())
	default:
		return fmt.Sprintf("%.1fms", float64(d.Microseconds())/1000)
	}
}
