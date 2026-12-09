// Command themis-core runs Themis's core: intake, the incident lifecycle and
// the jobs behind it.
//
// The database URL is read from DATABASE_URL, not a flag, so it does not show
// up in process listings. The Kubernetes connection follows the usual rules:
// --kubeconfig, then KUBECONFIG, then the in-cluster service account.
//
// themis-core secrets, run before the core starts, makes the Secrets Themis
// keeps for itself that don't exist yet; see package firststart.
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/hzerrad/themis/internal/core"
	"github.com/hzerrad/themis/internal/firststart"
	"github.com/hzerrad/themis/internal/platform/telemetry"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "secrets" {
		secrets(os.Args[2:])
		return
	}
	o := core.Options{DatabaseURL: os.Getenv("DATABASE_URL")}
	var kubeContext, setupAddr string
	var level slog.Level
	flag.StringVar(&o.ConfigPath, "config", "/etc/themis/themis.yaml", "path to the Themis configuration file")
	flag.StringVar(&o.HTTPAddr, "http-addr", ":8080", "address of the intake and API server")
	flag.StringVar(&o.GRPCAddr, "grpc-addr", ":9090", "address of the gRPC API for investigators")
	// It served Themis without sign-in until setup finished. It is accepted,
	// and ignored, so a chart from before still starts the core.
	flag.StringVar(&setupAddr, "setup-addr", "", "no longer used: the first admin signs in with the initial admin password")
	flag.StringVar(&o.ProbeAddr, "probe-addr", ":8081", "address of the /healthz and /readyz probes")
	flag.StringVar(&o.MetricsAddr, "metrics-addr", ":8082", `address of /metrics; "0" disables it`)
	flag.IntVar(&o.Workers, "workers", 10, "jobs to run at once")
	flag.StringVar(&kubeContext, "kube-context", "", "kubeconfig context to use; empty for the current one")
	flag.TextVar(&level, "log-level", slog.LevelInfo, "least severe level logged: debug, info, warn or error")
	flag.Parse()

	log := telemetry.NewLogger(os.Stdout, "core", level)
	slog.SetDefault(log)
	if setupAddr != "" {
		log.Warn("--setup-addr is no longer used: nothing listens there, and the first admin signs in with the initial admin password")
	}

	kube, err := ctrlconfig.GetConfigWithContext(kubeContext)
	if err != nil {
		fail(log, fmt.Errorf("kubernetes config: %w", err))
	}
	telemetry.ReportKubeWarnings(kube, log)
	o.Kubernetes = kube
	o.Logger = log

	if err := core.Run(ctrl.SetupSignalHandler(), o); err != nil {
		fail(log, err)
	}
}

func fail(log *slog.Logger, err error) {
	log.Error("themis-core stopped", telemetry.FieldError, err)
	os.Exit(1)
}

// secrets makes the Secrets Themis keeps for itself that don't exist yet.
func secrets(args []string) {
	fs := flag.NewFlagSet("secrets", flag.ExitOnError)
	p := firststart.Plan{Namespace: os.Getenv("POD_NAMESPACE")}
	var namespaces string
	fs.StringVar(&p.Namespace, "namespace", p.Namespace, "namespace of the Secrets; POD_NAMESPACE by default")
	fs.StringVar(&p.Release, "release", "themis", "Helm release the Secrets are labelled with")
	fs.StringVar(&p.Tokens, "tokens", "", "Secret holding Themis's tokens and settings key; empty makes none")
	fs.StringVar(&p.InitialAdmin, "initial-admin", "", "Secret holding the initial admin password; empty makes none")
	fs.StringVar(&p.Database, "database", "", "Secret holding the bundled database's password and DATABASE_URL; empty makes none")
	fs.StringVar(&p.DatabaseHost, "database-host", "", "host the bundled database is reached at")
	fs.StringVar(&p.IntakeToken, "intake-token", "", "Secret holding the intake token, made in each of --intake-token-namespaces")
	fs.StringVar(&namespaces, "intake-token-namespaces", "", "namespaces to make --intake-token in, comma-separated")
	fs.StringVar(&p.Out, "out", "", "folder to write the tokens and the initial admin password into, for the core")
	_ = fs.Parse(args)
	for ns := range strings.SplitSeq(namespaces, ",") {
		if ns = strings.TrimSpace(ns); ns != "" {
			p.IntakeNamespaces = append(p.IntakeNamespaces, ns)
		}
	}

	log := telemetry.NewLogger(os.Stdout, "core", slog.LevelInfo)
	kube, err := ctrlconfig.GetConfig()
	if err != nil {
		fail(log, fmt.Errorf("kubernetes config: %w", err))
	}
	c, err := kubernetes.NewForConfig(kube)
	if err != nil {
		fail(log, err)
	}
	if err := firststart.Run(ctrl.SetupSignalHandler(), c.CoreV1(), p); err != nil {
		fail(log, err)
	}
	log.Info("Themis's Secrets are in place")
}
