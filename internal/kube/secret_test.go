package kube

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T, handler http.HandlerFunc) (*Secret, string) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"namespace": "dns\n", "token": "first\n",
		"ca.crt": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(srv.URL)
	s, err := NewSecret("leases", dir, func(name string) string {
		return map[string]string{"KUBERNETES_SERVICE_HOST": u.Hostname(), "KUBERNETES_SERVICE_PORT": u.Port()}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestSecret(t *testing.T) {
	var auth []string
	stored := map[string]string{"other": "a2VlcA=="}
	s, dir := setup(t, func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/api/v1/namespaces/dns/secrets/leases" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Method == http.MethodPatch {
			if ct := r.Header.Get("Content-Type"); ct != "application/merge-patch+json" {
				t.Errorf("content type %s", ct)
			}
			var patch struct{ Data map[string]string }
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &patch); err != nil {
				t.Error(err)
			}
			for k, v := range patch.Data {
				stored[k] = v
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Secret", "data": stored})
	})
	if err := s.Save(t.Context(), map[string][]byte{"example.org": {0, 1, 255}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := s.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if string(data["example.org"]) != "\x00\x01\xff" || string(data["other"]) != "keep" {
		t.Errorf("data %q", data)
	}
	if len(auth) != 2 || auth[0] != "Bearer first" || auth[1] != "Bearer second" {
		t.Errorf("tokens %q, want the rotated one the second time", auth)
	}
}

func TestErrors(t *testing.T) {
	s, _ := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","message":"secrets \"leases\" is forbidden","data":{"x":"c2VjcmV0"}}`))
	})
	_, err := s.Load(t.Context())
	if err == nil || !strings.Contains(err.Error(), "is forbidden") || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Errorf("error %v, want the API server's message alone", err)
	}
	if _, err := NewSecret("x", t.TempDir(), func(string) string { return "" }); err == nil {
		t.Error("no error outside a pod")
	}
}
