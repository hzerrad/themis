// Package firststart makes the Secrets Themis keeps for itself, on its first
// start: its tokens, the initial admin password, the bundled database's
// password and the intake token Alertmanager sends from enrolled namespaces.
//
// The chart renders none of them, so Argo CD, Flux and helm upgrade never see
// them and never change or delete them. A Secret that exists is left as it
// is, whoever made it: making the random values once, here, is what keeps
// them.
package firststart

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// TokenKeys are the keys of the tokens Secret: a token for each caller of the
// core and the executor, and the secret that encrypts secret settings.
var TokenKeys = []string{"intake", "investigator", "admin", "executor", "settings"}

// Plan names the Secrets to make, in Namespace unless said otherwise. An
// empty name is a Secret Themis doesn't make, such as one the install
// provides.
type Plan struct {
	Namespace string
	// Release labels each Secret made, as the chart labels its resources.
	Release string

	Tokens       string
	InitialAdmin string
	// Database is the bundled PostgreSQL's Secret: its password, and the
	// DATABASE_URL that reaches it at DatabaseHost.
	Database     string
	DatabaseHost string
	// IntakeToken is a Secret with the intake token, made in each of
	// IntakeNamespaces, for Alertmanager to send.
	IntakeToken      string
	IntakeNamespaces []string

	// Out is a folder the core reads its tokens and the initial admin password
	// from, as files: tokens/<key> and initial-admin/password. A pod can't
	// mount a Secret its own init container makes until the kubelet next
	// refreshes the volume, a minute or more later. Empty writes none.
	Out string
}

// Run makes each Secret of the plan that doesn't exist, and writes the files
// the core reads.
func Run(ctx context.Context, c corev1client.SecretsGetter, p Plan) error {
	labels := map[string]string{
		"app.kubernetes.io/part-of":    "themis",
		"app.kubernetes.io/instance":   p.Release,
		"app.kubernetes.io/managed-by": "themis-core",
	}
	ensure := func(namespace, name string, newData func() (map[string][]byte, error)) (map[string][]byte, error) {
		return Ensure(ctx, c, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels}}, newData)
	}

	if p.Database != "" {
		if p.DatabaseHost == "" {
			return errors.New("the database Secret needs the database host")
		}
		if _, err := ensure(p.Namespace, p.Database, func() (map[string][]byte, error) {
			password := random(32)
			return map[string][]byte{
				"password":     []byte(password),
				"DATABASE_URL": fmt.Appendf(nil, "postgres://themis:%s@%s:5432/themis?sslmode=disable", password, p.DatabaseHost),
			}, nil
		}); err != nil {
			return err
		}
	}

	if p.Tokens != "" {
		tokens, err := ensure(p.Namespace, p.Tokens, func() (map[string][]byte, error) {
			data := map[string][]byte{}
			for _, key := range TokenKeys {
				data[key] = []byte(random(48))
			}
			return data, nil
		})
		if err != nil {
			return err
		}
		if err := write(p.Out, "tokens", tokens); err != nil {
			return err
		}
		if p.IntakeToken != "" {
			intake := tokens["intake"]
			if len(intake) == 0 {
				return fmt.Errorf("secret %s has no intake key", p.Tokens)
			}
			for _, ns := range p.IntakeNamespaces {
				if _, err := ensure(ns, p.IntakeToken, func() (map[string][]byte, error) {
					return map[string][]byte{"token": intake}, nil
				}); err != nil {
					return err
				}
			}
		}
	}

	if p.InitialAdmin != "" {
		admin, err := ensure(p.Namespace, p.InitialAdmin, func() (map[string][]byte, error) {
			return map[string][]byte{"password": []byte(random(32))}, nil
		})
		if err != nil {
			return err
		}
		if err := write(p.Out, "initial-admin", admin); err != nil {
			return err
		}
	}
	return nil
}

// Ensure returns the data of the Secret named like s, creating s with data
// from newData when there is none. An existing Secret is never changed. When
// another start creates it first, that one's data wins.
func Ensure(ctx context.Context, c corev1client.SecretsGetter, s *corev1.Secret, newData func() (map[string][]byte, error)) (map[string][]byte, error) {
	secrets := c.Secrets(s.Namespace)
	got, err := secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if err == nil {
		return got.Data, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	data, err := newData()
	if err != nil {
		return nil, err
	}
	s = s.DeepCopy()
	s.Type = corev1.SecretTypeOpaque
	s.Data = data
	if _, err := secrets.Create(ctx, s, metav1.CreateOptions{}); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("create secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		got, err := secrets.Get(ctx, s.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		return got.Data, nil
	}
	return data, nil
}

// write puts each key of data in its own file under out/dir.
func write(out, dir string, data map[string][]byte) error {
	if out == "" {
		return nil
	}
	dir = filepath.Join(out, dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for key, value := range data {
		if err := os.WriteFile(filepath.Join(dir, key), value, 0o600); err != nil {
			return err
		}
	}
	return nil
}

const alphanumeric = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// random returns n letters and digits from crypto/rand, safe in a URL.
func random(n int) string {
	b := make([]byte, n)
	for i := range b {
		// 248 is the largest multiple of 62 below 256: rejecting the bytes
		// above it keeps every letter equally likely.
		for {
			var c [1]byte
			_, _ = rand.Read(c[:]) // crypto/rand.Read never fails
			if c[0] < 248 {
				b[i] = alphanumeric[c[0]%62]
				break
			}
		}
	}
	return string(b)
}
