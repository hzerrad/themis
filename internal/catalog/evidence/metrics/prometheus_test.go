package metrics_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/promqltest"

	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
	"github.com/hzerrad/themis/internal/config"
)

// promServer answers each query with reply(query), and records the last
// query, the time it was asked as of, and the token it came with.
type promServer struct {
	reply            func(query string) (status int, body string)
	query, at, token string
}

func (p *promServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/prom/api/v1/query" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	p.query, p.at, p.token = r.FormValue("query"), r.FormValue("time"), r.Header.Get("Authorization")
	status, body := p.reply(p.query)
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, body)
}

func vector(series ...string) string {
	return `{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(series, ",") + `]}}`
}

func sample(container, value string) string {
	return fmt.Sprintf(`{"metric":{"container":%q},"value":[1730800000,%q]}`, container, value)
}

func newPrometheus(t *testing.T, srv *httptest.Server, edit func(*config.Prometheus)) metrics.Source {
	t.Helper()
	cfg := config.Prometheus{Address: srv.URL + "/prom"}
	if edit != nil {
		edit(&cfg)
	}
	src, err := metrics.NewPrometheus(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

var dotted = metrics.Pods{Namespace: "shop", Names: []string{"checkout-a", "checkout.b"}}

// Each question is one query about the pods' containers, whose series are
// read by container; a series without one, or without a number, is not.
func TestPrometheus_Queries(t *testing.T) {
	fake := &promServer{reply: func(string) (int, string) {
		return http.StatusOK, vector(sample("app", "123.5"), sample("", "999"), sample("idle", "NaN"))
	}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := newPrometheus(t, srv, func(c *config.Prometheus) { c.BearerTokenFile = tokenFile })

	for name, tc := range map[string]struct {
		read func() (metrics.Reading, error)
		want []string
	}{
		"memory": {
			func() (metrics.Reading, error) { return src.Memory(t.Context(), dotted, time.Hour) },
			[]string{"max by (container) (max by (pod, container) (container_memory_working_set_bytes{"},
		},
		"peak memory": {
			func() (metrics.Reading, error) { return src.PeakMemory(t.Context(), dotted, 2*time.Hour) },
			[]string{"max_over_time(container_memory_working_set_bytes{", "[7200s]"},
		},
		"cpu": {
			func() (metrics.Reading, error) { return src.CPU(t.Context(), dotted, time.Hour) },
			[]string{"avg_over_time((max by (pod, container) (deriv(container_cpu_usage_seconds_total{", "[120s])))[5m:])"},
		},
		"throttling": {
			func() (metrics.Reading, error) { return src.Throttling(t.Context(), dotted, time.Hour) },
			[]string{"container_cpu_cfs_throttled_periods_total{", "/ sum by (pod, container) (rate(container_cpu_cfs_periods_total{", "[3600s]"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := tc.read()
			if err != nil || !r.Answered() || len(r.Containers) != 1 || r.Containers["app"] != 123.5 {
				t.Errorf("reading = %+v, %v, want only app at 123.5", r, err)
			}
			// The pods' names are matched literally, and the pod's sandbox
			// and totals are left out.
			want := append(tc.want, `namespace="shop"`, "pod=~`checkout-a|checkout\\.b`", `container!=""`, `container!="POD"`)
			for _, w := range want {
				if !strings.Contains(fake.query, w) {
					t.Errorf("query %s lacks %s", fake.query, w)
				}
			}
			if fake.token != "Bearer s3cret" {
				t.Errorf("token = %q, want the file's", fake.token)
			}
		})
	}
}

func TestPrometheus_CantAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		status      int
		body        string
		edit        func(*config.Prometheus)
		unavailable string
		err         string
	}{
		"no series": {status: http.StatusOK, body: vector(), unavailable: "cAdvisor"},
		"a bad query": {
			status: http.StatusBadRequest, body: `{"status":"error","errorType":"bad_data","error":"parse error"}`,
			err: "answered 400 Bad Request: parse error",
		},
		"refused":        {status: http.StatusUnauthorized, body: "no", err: "bearerTokenFile"},
		"failing":        {status: http.StatusBadGateway, body: "<html>", err: "answered 502 Bad Gateway"},
		"not a result":   {status: http.StatusOK, body: "<html>", err: "something other than a query result"},
		"not a vector":   {status: http.StatusOK, body: `{"status":"success","data":{"resultType":"matrix","result":[]}}`, err: `"matrix"`},
		"no token":       {status: http.StatusOK, body: vector(), edit: func(c *config.Prometheus) { c.BearerTokenFile = "/nonexistent" }, err: "token"},
		"a hidden login": {status: http.StatusBadGateway, edit: withPassword, err: "xxxxx"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(&promServer{reply: func(string) (int, string) { return tc.status, tc.body }})
			defer srv.Close()
			r, err := newPrometheus(t, srv, tc.edit).Memory(t.Context(), dotted, time.Hour)
			switch {
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "hunter2")):
				t.Errorf("err = %v, want one saying %q", err, tc.err)
			case tc.err == "" && (err != nil || !strings.Contains(r.Unavailable, tc.unavailable)):
				t.Errorf("reading = %+v, %v, want unavailable saying %q", r, err, tc.unavailable)
			}
		})
	}
}

// Just after a gap in Prometheus's data, as when the cluster stopped running
// for a few minutes, it has fewer than two samples of the last 5 minutes, or
// none within the lookback, until its next scrapes, while the window still
// holds its figures. The alerts held up by the gap arrive then. What each
// container uses now is then the latest within the window, not none.
func TestPrometheus_NowJustAfterAGap(t *testing.T) {
	var queries []string
	recent := true
	fake := &promServer{reply: func(q string) (int, string) {
		queries = append(queries, q)
		if !recent && !strings.Contains(q, "last_over_time(") {
			return http.StatusOK, vector()
		}
		return http.StatusOK, vector(sample("app", "0.19"))
	}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	src := newPrometheus(t, srv, nil)
	reads := map[string]func() (metrics.Reading, error){
		"memory": func() (metrics.Reading, error) { return src.Memory(t.Context(), dotted, time.Hour) },
		"cpu":    func() (metrics.Reading, error) { return src.CPU(t.Context(), dotted, time.Hour) },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			recent, queries = true, nil
			if r, err := read(); err != nil || r.Containers["app"] != 0.19 || len(queries) != 1 {
				t.Fatalf("reading = %+v, %v after %d queries, want app at 0.19 from the one now", r, err, len(queries))
			}
			recent, queries = false, nil
			r, err := read()
			if err != nil || !r.Answered() || r.Containers["app"] != 0.19 {
				t.Fatalf("reading = %+v, %v, want app at 0.19, the latest within the window", r, err)
			}
			if len(queries) != 2 || !strings.Contains(queries[1], "[3600s:]") || !strings.Contains(queries[1], "max by (pod, container) (") {
				t.Errorf("queries = %q, want now, then each pod's latest within the hour", queries)
			}
		})
	}
	// Without figures in the window either, Prometheus has none for the pods.
	fake.reply = func(string) (int, string) { return http.StatusOK, vector() }
	if r, err := src.CPU(t.Context(), dotted, time.Hour); err != nil || r.Unavailable != metrics.NoCPUFigures {
		t.Errorf("reading = %+v, %v, want it unavailable, saying why", r, err)
	}
}

// labelled is a series with the labels given and a value.
func labelled(value string, labels ...string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(labels); i += 2 {
		m[labels[i]] = labels[i+1]
	}
	data, _ := json.Marshal(m) //nolint:errchkjson // a map of strings
	return fmt.Sprintf(`{"metric":%s,"value":[1730800000,%q]}`, data, value)
}

// History finds a ReplicaSet's pods by their owner, then reads how they ran
// by their names, over the lookback since asks for.
func TestPrometheus_History(t *testing.T) {
	var queries []string
	fake := &promServer{reply: func(q string) (int, string) {
		queries = append(queries, q)
		if strings.Contains(q, "kube_pod_owner") {
			return http.StatusOK, vector(
				labelled("1762200000", "pod", "checkout-5c6a1e2f3-a1b2c", "edge", "first"),
				labelled("1762300000", "pod", "checkout-5c6a1e2f3-a1b2c", "edge", "last"),
				labelled("1762100000", "pod", "checkout-5c6a1e2f3-d.e4f", "edge", "first"),
				labelled("1762250000", "pod", "checkout-5c6a1e2f3-d.e4f", "edge", "last"),
			)
		}
		return http.StatusOK, vector(
			labelled("4", "part", "restarts"),
			labelled("1762150000", "part", "first_restart"),
			labelled("1", "part", "oom_killed"),
			labelled("1762150000", "part", "first_oom_kill"),
			labelled("0.3", "part", "throttled"),
			labelled("1762160000", "part", "first_throttled"),
		)
	}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	since := time.Now().Add(-48 * time.Hour)
	r, err := newPrometheus(t, srv, nil).History(t.Context(), metrics.ReplicaSet{Namespace: "shop", Name: "checkout-5c6a1e2f3"}, since)
	if err != nil || !r.Answered() {
		t.Fatalf("record = %+v, %v", r, err)
	}
	if !r.SeenFrom.Equal(time.Unix(1762100000, 0)) || !r.SeenUntil.Equal(time.Unix(1762300000, 0)) {
		t.Errorf("seen %v to %v, want the earliest first and latest last of its pods", r.SeenFrom, r.SeenUntil)
	}
	if r.Restarts != 4 || r.OOMKilled != 1 || *r.Throttled != 0.3 || !r.FirstRestart.Equal(time.Unix(1762150000, 0)) || !r.FirstThrottled.Equal(time.Unix(1762160000, 0)) {
		t.Errorf("record = %+v, want each part read", r)
	}
	if len(queries) != 2 {
		t.Fatalf("queries = %q, want the pods, then how they ran", queries)
	}
	// Two days back at a thousand steps is a step of 173 seconds.
	for _, want := range []string{`owner_kind="ReplicaSet"`, `owner_name="checkout-5c6a1e2f3"`, `namespace="shop"`, ":173s]"} {
		if !strings.Contains(queries[0], want) {
			t.Errorf("query %s lacks %s", queries[0], want)
		}
	}
	for _, want := range []string{
		"pod=~`checkout-5c6a1e2f3-a1b2c|checkout-5c6a1e2f3-d\\.e4f`", "kube_pod_container_status_restarts_total{",
		`reason="OOMKilled"`, "container_cpu_cfs_throttled_periods_total{", ">= 0.25", "[3600s]", ":173s]",
	} {
		if !strings.Contains(queries[1], want) {
			t.Errorf("query %s lacks %s", queries[1], want)
		}
	}
}

// A ReplicaSet the history has none of is one it can't say anything about,
// and the lookback never goes past the cost bound.
func TestPrometheus_HistoryHasNone(t *testing.T) {
	fake := &promServer{reply: func(string) (int, string) { return http.StatusOK, vector() }}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	r, err := newPrometheus(t, srv, nil).History(t.Context(), metrics.ReplicaSet{Namespace: "shop", Name: "old"}, time.Now().Add(-400*24*time.Hour))
	if err != nil || r.Answered() || r.Unavailable != metrics.NotInHistory("old") {
		t.Errorf("record = %+v, %v, want it to say Prometheus has none of its pods", r, err)
	}
	if !strings.Contains(fake.query, "[2592000s:2592s]") {
		t.Errorf("query %s, want 30 days back at most", fake.query)
	}
}

// Use reads each container's average share of its limits over the span, as
// of its end, for the pods the ReplicaSet owned then: a ReplicaSet the
// history has no figures of says so.
func TestPrometheus_Use(t *testing.T) {
	answer := vector(
		labelled("0.46", "part", "memory", "container", "app"),
		labelled("0.2", "part", "cpu", "container", "app"),
		labelled("0.1", "part", "memory", "container", "sidecar"),
		labelled("0.9", "part", "memory"),
	)
	fake := &promServer{reply: func(string) (int, string) { return http.StatusOK, answer }}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	src := newPrometheus(t, srv, nil)
	rs := metrics.ReplicaSet{Namespace: "shop", Name: "checkout-5c6a1e2f3"}
	from := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)

	u, err := src.Use(t.Context(), rs, from, from.Add(48*time.Hour))
	if err != nil || !u.Answered() || u.Memory["app"] != 0.46 || u.Memory["sidecar"] != 0.1 || u.CPU["app"] != 0.2 || len(u.Memory) != 2 || len(u.CPU) != 1 {
		t.Fatalf("use = %+v, %v, want each container's share by part", u, err)
	}
	if fake.at != fmt.Sprint(from.Add(48*time.Hour).Unix()) {
		t.Errorf("asked as of %q, want the span's end", fake.at)
	}
	// Two days at a thousand steps is a step of 173 seconds, and CPU use at
	// each step is over the whole step.
	for _, want := range []string{"[172800s:173s]", "deriv(container_cpu_usage_seconds_total{namespace=\"shop\", container!=\"\", container!=\"POD\"}[173s])"} {
		if !strings.Contains(fake.query, want) {
			t.Errorf("query %s lacks %s", fake.query, want)
		}
	}

	answer = vector()
	u, err = src.Use(t.Context(), rs, from, from.Add(time.Hour))
	if err != nil || u.Answered() || !strings.Contains(u.Unavailable, "checkout-5c6a1e2f3 from 2026-10-20T08:00:00Z to 2026-10-20T09:00:00Z") {
		t.Errorf("use = %+v, %v, want it to say Prometheus has no figures then", u, err)
	}
}

// promQLServer answers queries as Prometheus would, from the series load
// writes, in promqltest's load format, from the epoch.
func promQLServer(t *testing.T, load string) *httptest.Server {
	t.Helper()
	store := promqltest.LoadedStorage(t, load)
	engine := promqltest.NewTestEngine(t, false, 0, 10_000_000)
	fake := &promServer{}
	fake.reply = func(query string) (int, string) {
		at, err := strconv.ParseInt(fake.at, 10, 64)
		if err != nil {
			return http.StatusBadRequest, err.Error()
		}
		q, err := engine.NewInstantQuery(t.Context(), store, nil, query, time.Unix(at, 0))
		if err != nil {
			return http.StatusBadRequest, fmt.Sprintf(`{"status":"error","error":%q}`, err.Error())
		}
		defer q.Close()
		v, err := q.Exec(t.Context()).Vector()
		if err != nil {
			return http.StatusBadRequest, fmt.Sprintf(`{"status":"error","error":%q}`, err.Error())
		}
		out := make([]string, 0, len(v))
		for _, s := range v {
			m, _ := json.Marshal(s.Metric.Map()) //nolint:errchkjson // a map of strings
			out = append(out, fmt.Sprintf(`{"metric":%s,"value":[%d,"%g"]}`, m, at, s.F))
		}
		return http.StatusOK, vector(out...)
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return srv
}

// A container's share of its CPU limit is what it used, however short its
// runs and however young its pod: cAdvisor starts a series at each run of a
// container, and a rate over minutes reads a run of 30 seconds, or a pod 2
// minutes old, as idle for the rest.
func TestPrometheus_UseOfShortRuns(t *testing.T) {
	const limit = 0.01 // 10m, scraped every 15s
	var load strings.Builder
	load.WriteString("load 15s\n")
	series := func(name, labels string, values []string) {
		fmt.Fprintf(&load, "  %s{namespace=\"shop\", %s} %s\n", name, labels, strings.Join(values, " "))
	}
	// at is a series over 20 minutes, from sample start on, else none.
	const samples = 80
	at := func(start int, value func(i int) float64) []string {
		out := make([]string, samples)
		for i := range out {
			out[i] = "_"
			if i >= start {
				out[i] = strconv.FormatFloat(value(i-start), 'g', -1, 64)
			}
		}
		return out
	}
	pod := func(rs, pod string, start int) {
		series("kube_pod_owner", fmt.Sprintf(`owner_kind="ReplicaSet", owner_name=%q, pod=%q`, rs, pod), at(start, func(int) float64 { return 1 }))
		for resource, v := range map[string]float64{"cpu": limit, "memory": 100} {
			series("kube_pod_container_resource_limits", fmt.Sprintf(`pod=%q, container="app", resource=%q`, pod, resource), at(start, func(int) float64 { return v }))
		}
	}
	// crashing's container runs for 30 seconds at all of its limit, then
	// restarts: each run is a series of two samples, then goes stale.
	pod("crashing", "crashing-a", 0)
	for run := range 40 {
		values := at(samples, nil)
		values[2*run], values[2*run+1] = "0", strconv.FormatFloat(15*limit, 'g', -1, 64)
		if 2*run+2 < len(values) {
			values[2*run+2] = "stale"
		}
		runs := fmt.Sprintf(`pod="crashing-a", container="app", id="run-%d"`, run)
		series("container_cpu_usage_seconds_total", runs, values)
		values[2*run], values[2*run+1] = "50", "50"
		series("container_memory_working_set_bytes", runs, values)
	}
	// young's pod started 2 minutes before the end, and uses 40% of its limit.
	pod("young", "young-a", 72)
	series("container_cpu_usage_seconds_total", `pod="young-a", container="app", id="run-0"`, at(72, func(i int) float64 { return float64(i) * 15 * 0.4 * limit }))

	src := newPrometheus(t, promQLServer(t, load.String()), nil)
	end := time.Unix((samples-1)*15, 0)
	for name, tc := range map[string]struct {
		rs          string
		from        time.Time
		cpu, memory float64
	}{
		"restarting every 30s": {rs: "crashing", from: end.Add(-10 * time.Minute), cpu: 1, memory: 0.5},
		"2 minutes old":        {rs: "young", from: end.Add(-2 * time.Minute), cpu: 0.4},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := src.Use(t.Context(), metrics.ReplicaSet{Namespace: "shop", Name: tc.rs}, tc.from, end)
			if err != nil || !u.Answered() {
				t.Fatalf("use = %+v, %v", u, err)
			}
			if got := u.CPU["app"]; math.Abs(got-tc.cpu) > 0.02 {
				t.Errorf("CPU share = %v, want %v", got, tc.cpu)
			}
			if got := u.Memory["app"]; tc.memory != 0 && math.Abs(got-tc.memory) > 0.02 {
				t.Errorf("memory share = %v, want %v", got, tc.memory)
			}
		})
	}
}

// A password in the address is never shown.
func withPassword(c *config.Prometheus) {
	c.Address = strings.Replace(c.Address, "http://", "http://admin:hunter2@", 1)
}

// stub answers every question with one reading or error.
type stub struct {
	name string
	r    metrics.Reading
	h    metrics.Record
	u    metrics.Use
	err  error
}

func (s stub) Name() string { return s.name }

func (s stub) Memory(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return s.r, s.err
}

func (s stub) PeakMemory(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return s.r, s.err
}

func (s stub) CPU(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return s.r, s.err
}

func (s stub) Throttling(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return s.r, s.err
}

func (s stub) History(context.Context, metrics.ReplicaSet, time.Time) (metrics.Record, error) {
	return s.h, s.err
}

func (s stub) Use(context.Context, metrics.ReplicaSet, time.Time, time.Time) (metrics.Use, error) {
	return s.u, s.err
}

// Answering a query doesn't show Prometheus scrapes the kubelet's cAdvisor:
// its health says which container figures it has none of in the namespaces
// watched, and what to check.
func TestPrometheus_HealthWithoutContainerFigures(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(&promServer{reply: func(q string) (int, string) {
		asked = append(asked, q)
		if strings.Contains(q, "container_memory_working_set_bytes") {
			return http.StatusOK, vector()
		}
		return http.StatusOK, vector(sample("", "1"))
	}})
	defer srv.Close()
	served, err := metrics.FromConfig(config.Metrics{Prometheus: &config.Prometheus{Address: srv.URL + "/prom"}, Kubernetes: config.MetricsAPI{Disabled: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := served.Health(t.Context(), []string{"shop", "pay.ments"})
	if len(h) != 1 || h[0].Err != nil || h[0].Missing != "Prometheus has no container memory figures in shop, pay.ments: check that it scrapes the kubelet's cAdvisor metrics" {
		t.Errorf("health = %+v, want memory figures missing in the namespaces", h)
	}
	if q := strings.Join(asked, "\n"); !strings.Contains(q, "namespace=~`shop|pay\\.ments`") || !strings.Contains(q, "container_cpu_usage_seconds_total") {
		t.Errorf("queries = %s, want both series asked for in the namespaces", q)
	}
}
