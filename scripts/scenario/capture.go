package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/hzerrad/themis/eval"
	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
	"github.com/hzerrad/themis/internal/config"
)

// capture writes a case of a live cluster: scenario capture -pack <pack>
// -case <name> -namespace <ns> -deployment <name>.
func capture(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	kubeContext := fs.String("context", "", "the kubeconfig context of the cluster; the current one when empty")
	namespace := fs.String("namespace", "", "the target's namespace")
	deployment := fs.String("deployment", "", "the target Deployment")
	pack := fs.String("pack", "", "the scenario pack the case belongs to")
	name := fs.String("case", "", "the case's name, and its folder's")
	out := fs.String("out", "", "the folder to write the case's folder in; scenarios/<pack>/eval when empty")
	prometheus := fs.String("prometheus", "", "the Prometheus address Themis would read; empty reaches -prometheus-service through the API server")
	service := fs.String("prometheus-service", "monitoring/monitoring-prometheus-server:80", "the Prometheus service, as namespace/name:port")
	noMetrics := fs.Bool("no-metrics", false, "capture no metrics.yaml, as for an install with no metrics source")
	_ = fs.Parse(args)
	if *namespace == "" || *deployment == "" || *pack == "" || *name == "" {
		return errors.New("capture needs -pack, -case, -namespace and -deployment")
	}

	cfg, err := ctrlconfig.GetConfigWithContext(*kubeContext)
	if err != nil {
		return err
	}
	objects, err := client.New(cfg, client.Options{Scheme: clientgoscheme.Scheme})
	if err != nil {
		return err
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	live := eval.Live{Objects: objects, Logs: evidence.ClientsetLogs{Clientset: clientset}}
	if !*noMetrics {
		address := *prometheus
		if address == "" {
			proxy, err := serviceProxy(ctx, cfg, *service)
			if err != nil {
				return err
			}
			defer func() { _ = proxy.Close() }()
			address = "http://" + proxy.Addr
		}
		if live.Metrics, err = metrics.NewPrometheus(config.Prometheus{Address: address}); err != nil {
			return err
		}
		if live.Alerts, err = firing(ctx, address, *namespace); err != nil {
			return err
		}
	}
	captured, err := eval.Capture(ctx, live, eval.Capturing{
		Root: root, Pack: *pack, Name: *name, Dir: *out,
		Target: eval.Target{Kind: "Deployment", Namespace: *namespace, Name: *deployment},
		Now:    time.Now().UTC().Truncate(time.Second),
	})
	if err != nil {
		return err
	}
	fmt.Printf("Captured %s: %d objects, %d pods, %d log files, metrics: %t, %d secrets redacted.\n",
		captured.Dir, captured.Objects, captured.Pods, captured.Logs, captured.Metrics, captured.Redactions)
	if len(captured.Firing) > 0 {
		fmt.Printf("Alerts firing about %s: %s. The case's alert: %s.\n", *deployment, strings.Join(captured.Firing, ", "), orNone(captured.Alert))
	}
	for _, s := range captured.Skipped {
		fmt.Printf("Left out: %s.\n", s)
	}
	fmt.Println("Write the case's truth in case.yaml, marked TODO, then run `make eval-bundles`.")
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "none the pack answers"
	}
	return s
}

// serviceProxy serves, on a local port, the service named namespace/name:port
// through the API server's service proxy, so no port-forward is left running.
func serviceProxy(ctx context.Context, cfg *rest.Config, service string) (*http.Server, error) {
	ns, svcPort, ok := strings.Cut(service, "/")
	svc, port, ok2 := strings.Cut(svcPort, ":")
	if !ok || !ok2 || ns == "" || svc == "" {
		return nil, fmt.Errorf("-prometheus-service %q must be namespace/name:port", service)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("-prometheus-service %q: the port is a number", service)
	}
	host, err := url.Parse(cfg.Host)
	if err != nil {
		return nil, err
	}
	transport, err := rest.TransportFor(cfg)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(host.Path, "/") + "/api/v1/namespaces/" + ns + "/services/" + svc + ":" + port + "/proxy"
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = host.Scheme, host.Host, host.Host
			r.Out.URL.Path = base + r.In.URL.Path
			r.Out.URL.RawPath = ""
		},
		Transport: transport,
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Addr: l.Addr().String(), Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return srv, nil
}

// firing reads the alerts Prometheus has firing in namespace.
func firing(ctx context.Context, address, namespace string) ([]eval.Alert, error) {
	form := url.Values{"query": {fmt.Sprintf(`ALERTS{alertstate="firing", namespace=%q}`, namespace)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(address, "/")+"/api/v1/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read alerts: Prometheus answered %s", res.Status)
	}
	var out struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	alerts := make([]eval.Alert, 0, len(out.Data.Result))
	for _, r := range out.Data.Result {
		alerts = append(alerts, eval.Alert{Name: r.Metric["alertname"], Labels: r.Metric})
	}
	return alerts, nil
}
