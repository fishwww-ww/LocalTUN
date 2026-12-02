package sshutil

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestResolveIdentitiesReturnsAllExistingDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}

	edPath := filepath.Join(sshDir, "id_ed25519")
	rsaPath := filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(edPath, []byte("ed"), 0600); err != nil {
		t.Fatalf("write id_ed25519: %v", err)
	}
	if err := os.WriteFile(rsaPath, []byte("rsa"), 0600); err != nil {
		t.Fatalf("write id_rsa: %v", err)
	}

	got, err := ResolveIdentities("")
	if err != nil {
		t.Fatalf("ResolveIdentities returned error: %v", err)
	}
	want := []string{edPath, rsaPath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveIdentities = %v, want %v", got, want)
	}
}

func TestResolveIdentitiesOnlyRSA(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}

	rsaPath := filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(rsaPath, []byte("rsa"), 0600); err != nil {
		t.Fatalf("write id_rsa: %v", err)
	}

	got, err := ResolveIdentities("")
	if err != nil {
		t.Fatalf("ResolveIdentities returned error: %v", err)
	}
	want := []string{rsaPath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveIdentities = %v, want %v", got, want)
	}
}

func TestResolveIdentitiesNoDefaultKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if _, err := ResolveIdentities(""); err == nil {
		t.Fatal("expected error when no default SSH keys exist")
	}
}

func TestResolveIdentitiesExplicitPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := ResolveIdentities("~/custom_key")
	if err != nil {
		t.Fatalf("ResolveIdentities returned error: %v", err)
	}
	want := []string{filepath.Join(home, "custom_key")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveIdentities = %v, want %v", got, want)
	}
}

func TestBuildClientConfigFallsBackToRSAWhenEd25519Rejected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}

	edPEM, _ := generateEd25519Key(t)
	rsaPEM, rsaPub := generateRSAKey(t)
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519"), edPEM, 0600); err != nil {
		t.Fatalf("write id_ed25519: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "id_rsa"), rsaPEM, 0600); err != nil {
		t.Fatalf("write id_rsa: %v", err)
	}

	clientCfg, err := BuildClientConfig(Options{User: "root"})
	if err != nil {
		t.Fatalf("BuildClientConfig returned error: %v", err)
	}

	serverHostPEM, _ := generateEd25519Key(t)
	serverHostSigner, err := ssh.ParsePrivateKey(serverHostPEM)
	if err != nil {
		t.Fatalf("parse server host key: %v", err)
	}

	var triedKeys int
	serverCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			triedKeys++
			if bytes.Equal(key.Marshal(), rsaPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, os.ErrPermission
		},
	}
	serverCfg.AddHostKey(serverHostSigner)

	clientConn, serverConn := newBufferedPipe()
	defer clientConn.Close()
	defer serverConn.Close()

	serverErrCh := make(chan error, 1)
	go func() {
		conn, chans, reqs, err := ssh.NewServerConn(serverConn, serverCfg)
		if err != nil {
			serverErrCh <- err
			return
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			for ch := range chans {
				_ = ch.Reject(ssh.UnknownChannelType, "unused")
			}
		}()
		serverErrCh <- nil
		_ = conn.Wait()
	}()

	sshConn, _, _, err := ssh.NewClientConn(clientConn, "test-server", clientCfg)
	if err != nil {
		t.Fatalf("expected SSH auth to fall back to id_rsa, got error: %v", err)
	}
	_ = sshConn.Close()

	if err := <-serverErrCh; err != nil {
		t.Fatalf("server handshake failed: %v", err)
	}
	if triedKeys < 2 {
		t.Fatalf("expected server to see ed25519 then rsa, saw %d attempts", triedKeys)
	}
}

func TestBuildClientConfigSkipsUnreadableDefaultKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatalf("mkdir .ssh: %v", err)
	}

	rsaPEM, _ := generateRSAKey(t)
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519"), []byte("not-a-valid-key"), 0600); err != nil {
		t.Fatalf("write invalid id_ed25519: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "id_rsa"), rsaPEM, 0600); err != nil {
		t.Fatalf("write id_rsa: %v", err)
	}

	cfg, err := BuildClientConfig(Options{User: "root"})
	if err != nil {
		t.Fatalf("expected BuildClientConfig to fall back to valid id_rsa, got: %v", err)
	}
	if len(cfg.Auth) != 1 {
		t.Fatalf("expected 1 auth method, got %d", len(cfg.Auth))
	}
}

func TestBuildClientConfigExplicitInvalidKeyFails(t *testing.T) {
	dir := t.TempDir()
	badKey := filepath.Join(dir, "bad_key")
	if err := os.WriteFile(badKey, []byte("invalid"), 0600); err != nil {
		t.Fatalf("write bad_key: %v", err)
	}

	if _, err := BuildClientConfig(Options{User: "root", Identity: badKey}); err == nil {
		t.Fatal("expected error when explicit identity file is invalid")
	}
}

func generateEd25519Key(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal ed25519 key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("new ed25519 public key: %v", err)
	}
	return pem.EncodeToMemory(block), sshPub
}

func generateRSAKey(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(priv),
	})
	sshPub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("new rsa public key: %v", err)
	}
	return pemBytes, sshPub
}

type memBuf struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newMemBuf() *memBuf {
	m := &memBuf{}
	m.cond = sync.NewCond(&m.mu)
	return m
}

func (m *memBuf) Read(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.buf.Len() == 0 && !m.closed {
		m.cond.Wait()
	}
	if m.buf.Len() == 0 {
		return 0, io.EOF
	}
	return m.buf.Read(p)
}

func (m *memBuf) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := m.buf.Write(p)
	m.cond.Broadcast()
	return n, err
}

func (m *memBuf) Close() error {
	m.mu.Lock()
	m.closed = true
	m.cond.Broadcast()
	m.mu.Unlock()
	return nil
}

type memConn struct {
	in  *memBuf
	out *memBuf
}

func newBufferedPipe() (net.Conn, net.Conn) {
	c2s := newMemBuf()
	s2c := newMemBuf()
	return &memConn{in: s2c, out: c2s}, &memConn{in: c2s, out: s2c}
}

func (c *memConn) Read(b []byte) (int, error)         { return c.in.Read(b) }
func (c *memConn) Write(b []byte) (int, error)        { return c.out.Write(b) }
func (c *memConn) Close() error                       { _ = c.in.Close(); return c.out.Close() }
func (c *memConn) LocalAddr() net.Addr                { return memAddr("local") }
func (c *memConn) RemoteAddr() net.Addr               { return memAddr("remote") }
func (c *memConn) SetDeadline(time.Time) error        { return nil }
func (c *memConn) SetReadDeadline(time.Time) error    { return nil }
func (c *memConn) SetWriteDeadline(time.Time) error   { return nil }

type memAddr string

func (a memAddr) Network() string { return "mem" }
func (a memAddr) String() string  { return string(a) }
