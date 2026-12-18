package tlscert

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func paths(t *testing.T) (string, string) {
	d := filepath.Join(t.TempDir(), "sub")
	return filepath.Join(d, "tls.crt"), filepath.Join(d, "tls.key")
}

func TestCreateThenLoadSameFingerprint(t *testing.T) {
	c, k := paths(t)
	_, fp1, created1, err := LoadOrCreate(c, k)
	if err != nil || !created1 {
		t.Fatalf("first: %v created=%v", err, created1)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(fp1) {
		t.Fatalf("fingerprint %q", fp1)
	}
	_, fp2, created2, err := LoadOrCreate(c, k)
	if err != nil || created2 || fp2 != fp1 {
		t.Fatalf("second: %v created=%v fp=%s", err, created2, fp2)
	}
}

func TestKeyFileMode0600(t *testing.T) {
	c, k := paths(t)
	if _, _, _, err := LoadOrCreate(c, k); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(k)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", st.Mode(), err)
	}
	if st, _ := os.Stat(filepath.Dir(k)); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}
}

func TestOnlyOneFileIsError(t *testing.T) {
	c, k := paths(t)
	if _, _, _, err := LoadOrCreate(c, k); err != nil {
		t.Fatal(err)
	}
	os.Remove(k)
	if _, _, _, err := LoadOrCreate(c, k); err == nil {
		t.Fatal("expected error with only the certificate")
	}
}

func TestCertificateProperties(t *testing.T) {
	c, k := paths(t)
	cert, fp, _, err := LoadOrCreate(c, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.IsCA || leaf.Subject.CommonName != "asterism" || Fingerprint(leaf.Raw) != fp {
		t.Fatalf("unexpected certificate: %+v", leaf.Subject)
	}
}

func pinnedClient(fp string) *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if got := Fingerprint(cs.PeerCertificates[0].Raw); got != fp {
				return errors.New("fingerprint mismatch")
			}
			return nil
		},
	}}}
}

func TestPinnedClient(t *testing.T) {
	c, k := paths(t)
	cert, fp, _, err := LoadOrCreate(c, k)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	srv.StartTLS()
	defer srv.Close()

	resp, err := pinnedClient(fp).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	wrong := pinnedClient(Fingerprint([]byte("other")))
	if resp, err := wrong.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("wrong fingerprint accepted")
	}
}
