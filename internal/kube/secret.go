// Package kube reads and writes one Kubernetes Secret. It uses the API server
// directly: two requests don't justify linking the Kubernetes client.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ServiceAccountDir is where Kubernetes mounts a pod's service account.
const ServiceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// maxResponse is above the largest Secret, 1 MiB before base64.
const maxResponse = 4 << 20

// Secret is a Secret in the pod's namespace.
type Secret struct {
	name   string
	url    string
	token  string // file
	client *http.Client
}

// NewSecret returns the Secret called name, reached with the pod's service
// account in dir. getenv is os.Getenv.
func NewSecret(name, dir string, getenv func(string) string) (*Secret, error) {
	host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a Kubernetes pod: KUBERNETES_SERVICE_HOST is not set")
	}
	namespace, err := os.ReadFile(filepath.Join(dir, "namespace")) //nolint:gosec // the service account's directory
	if err != nil {
		return nil, fmt.Errorf("read the pod's namespace: %w", err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt")) //nolint:gosec // the service account's directory
	if err != nil {
		return nil, fmt.Errorf("read the cluster's CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the cluster's CA file has no certificate")
	}
	return &Secret{
		name: name,
		url: "https://" + net.JoinHostPort(host, port) + "/api/v1/namespaces/" +
			url.PathEscape(strings.TrimSpace(string(namespace))) + "/secrets/" + url.PathEscape(name),
		token: filepath.Join(dir, "token"),
		client: &http.Client{
			Timeout:   15 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
	}, nil
}

type object struct {
	Data map[string][]byte `json:"data"` // base64 in JSON, as the API has it
}

// Load returns the Secret's data.
func (s *Secret) Load(ctx context.Context) (map[string][]byte, error) {
	body, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	var o object
	if err := json.Unmarshal(body, &o); err != nil {
		return nil, fmt.Errorf("read Secret %s: the API server's answer is not JSON", s.name)
	}
	return o.Data, nil
}

// Save sets the given keys of the Secret and leaves its other keys alone.
func (s *Secret) Save(ctx context.Context, data map[string][]byte) error {
	body, err := json.Marshal(object{Data: data})
	if err != nil {
		return err
	}
	_, err = s.do(ctx, http.MethodPatch, body)
	return err
}

func (s *Secret) do(ctx context.Context, method string, body []byte) ([]byte, error) {
	token, err := os.ReadFile(s.token) // each time, as Kubernetes rotates it
	if err != nil {
		return nil, fmt.Errorf("read the service account token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s Secret %s: %w", method, s.name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, fmt.Errorf("%s Secret %s: %w", method, s.name, err)
	}
	if resp.StatusCode != http.StatusOK {
		// Only the API server's message: the body of a Secret stays out of logs.
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(answer, &status)
		return nil, fmt.Errorf("%s Secret %s: %s: %s", method, s.name, resp.Status, status.Message)
	}
	return answer, nil
}
