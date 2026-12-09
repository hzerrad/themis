package firststart_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/hzerrad/themis/internal/firststart"
)

func plan(out string) firststart.Plan {
	return firststart.Plan{
		Namespace: "themis", Release: "themis",
		Tokens: "themis-tokens", InitialAdmin: "themis-initial-admin",
		Database: "themis-database", DatabaseHost: "themis-postgres",
		IntakeToken: "themis-intake-token", IntakeNamespaces: []string{"shop"},
		Out: out,
	}
}

func secret(t *testing.T, c *fake.Clientset, ns, name string) map[string][]byte {
	t.Helper()
	s, err := c.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return s.Data
}

// The first start makes every Secret; a later one, as after a restart or a
// re-sync, keeps them all, including one the chart made before.
func TestRunMakesOnceAndKeeps(t *testing.T) {
	ctx := context.Background()
	alpha3 := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "themis", Name: "themis-database"},
		Data:       map[string][]byte{"password": []byte("from-helm"), "DATABASE_URL": []byte("postgres://themis:from-helm@x/themis")},
	}
	c := fake.NewClientset(alpha3)
	out := t.TempDir()
	if err := firststart.Run(ctx, c.CoreV1(), plan(out)); err != nil {
		t.Fatal(err)
	}

	if got := string(secret(t, c, "themis", "themis-database")["password"]); got != "from-helm" {
		t.Errorf("an existing database Secret was changed: password %q", got)
	}
	tokens := secret(t, c, "themis", "themis-tokens")
	for _, key := range firststart.TokenKeys {
		if len(tokens[key]) != 48 {
			t.Errorf("token %s = %q, want 48 random characters", key, tokens[key])
		}
		file, err := os.ReadFile(filepath.Join(out, "tokens", key)) //nolint:gosec // a test folder
		if err != nil || string(file) != string(tokens[key]) {
			t.Errorf("file tokens/%s = %q, %v; want the Secret's value", key, file, err)
		}
	}
	if got := string(secret(t, c, "shop", "themis-intake-token")["token"]); got != string(tokens["intake"]) {
		t.Errorf("intake token in shop = %q, want the core's", got)
	}
	admin := secret(t, c, "themis", "themis-initial-admin")["password"]
	file, _ := os.ReadFile(filepath.Join(out, "initial-admin", "password")) //nolint:gosec // a test folder
	if len(admin) != 32 || string(file) != string(admin) {
		t.Errorf("initial admin password %q, file %q", admin, file)
	}

	// A second start, into a folder holding the first start's files.
	if err := firststart.Run(ctx, c.CoreV1(), plan(out)); err != nil {
		t.Fatal(err)
	}
	if again := secret(t, c, "themis", "themis-tokens"); string(again["settings"]) != string(tokens["settings"]) {
		t.Error("a second start changed the tokens")
	}

	// A new database Secret's URL holds its password.
	fresh := fake.NewClientset()
	p := plan("")
	p.Tokens, p.InitialAdmin = "", ""
	if err := firststart.Run(ctx, fresh.CoreV1(), p); err != nil {
		t.Fatal(err)
	}
	db := secret(t, fresh, "themis", "themis-database")
	if want := "postgres://themis:" + string(db["password"]) + "@themis-postgres:5432/"; !strings.HasPrefix(string(db["DATABASE_URL"]), want) {
		t.Errorf("DATABASE_URL = %q, want it to start %q", db["DATABASE_URL"], want)
	}
}

// Two starts at once, as in a rolling update: the one that creates the
// Secret second takes the first one's values.
func TestEnsureLosingRaceTakesWinner(t *testing.T) {
	c := fake.NewClientset()
	c.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		winner := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "themis", Name: "s"}, Data: map[string][]byte{"k": []byte("winner")}}
		if err := c.Tracker().Add(winner); err != nil {
			t.Fatal(err)
		}
		return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, "s")
	})
	got, err := firststart.Ensure(context.Background(), c.CoreV1(),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "themis", Name: "s"}},
		func() (map[string][]byte, error) { return map[string][]byte{"k": []byte("loser")}, nil })
	if err != nil || string(got["k"]) != "winner" {
		t.Errorf("Ensure = %q, %v; want the winner's value", got["k"], err)
	}
}
