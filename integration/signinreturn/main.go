// Command signinreturn is a disposable local qualification harness for the
// native sign-in browser return. It provisions a fresh company18+combined19
// installation on an operator-provided disposable TLS PostgreSQL cluster, starts
// the Prosody account-host composition (private-use issuer return, native
// passwordless methods, account-home return fallback) on a local HTTPS listener,
// creates one verified synthetic account through captured local mail, and prints
// the origin plus credentials so the full authorize->signin->auth->consent->
// callback journey can be exercised with an external cookie-jar client.
//
// It is operator qualification tooling, not a runtime host or installer. It never
// touches a non-fixture database: the target database name must begin with
// amos_identity_test_. Credentials are read from a private roles file and never
// printed. It performs no deployment, signing or paid-provider action.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ajent-social/amos/apphost"
	"github.com/ajent-social/amos/delivery/email/localcapture"
	"github.com/ajent-social/amos/identity/issuer"
	"github.com/ajent-social/amos/operations/identitybootstrap"
	"github.com/ajent-social/amos/recovery/filestore"
	"github.com/ajent-social/amos/storage"
	"github.com/ajent-social/amos/ui/authpassword"
	"github.com/google/uuid"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "signinreturn:", err)
		os.Exit(1)
	}
}

func run() error {
	var host, caPath, rolesPath, dir, database string
	var port int
	flag.StringVar(&host, "host", "", "fixture DNS name in the server certificate")
	flag.IntVar(&port, "port", 0, "fixture TCP port")
	flag.StringVar(&caPath, "ca", "", "fixture CA certificate path")
	flag.StringVar(&rolesPath, "roles", "", "private roles JSON (owner/runtime/founder/labels passwords)")
	flag.StringVar(&dir, "dir", "", "private qualification output directory")
	flag.StringVar(&database, "database", "", "fixture database (must begin amos_identity_test_)")
	flag.Parse()
	if host == "" || port == 0 || caPath == "" || rolesPath == "" || dir == "" || !strings.HasPrefix(database, "amos_identity_test_") {
		return fmt.Errorf("all flags required and database must be an amos_identity_test_ fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	var roles map[string]string
	rb, err := os.ReadFile(rolesPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(rb, &roles); err != nil {
		return err
	}
	ca, err := os.ReadFile(caPath)
	if err != nil {
		return err
	}
	scope := filestore.Scope{InstallationID: mustID(), ApplicationID: mustID(), EnvironmentID: mustID()}

	// Fresh owner-custodied native recovery key set.
	storeDir := filepath.Join(dir, "keys", "store")
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0700); err != nil {
		return err
	}
	storeID := mustID()
	nativeCfg, err := filestore.GenerateNative(ctx, filestore.GenerateConfig{
		Directory: storeDir, StoreID: storeID, Scope: scope,
		ActiveMaterialKeyID: "material-v1", MaterialKeyIDs: []string{"material-v1"},
	})
	if err != nil {
		return fmt.Errorf("generate native keys: %w", err)
	}
	store, err := filestore.Open(filestore.StoreConfig{Directory: storeDir, StoreID: storeID})
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	set, err := store.Native(ctx, nativeCfg)
	if err != nil {
		return err
	}

	owner := storage.RuntimeConfig{
		Host: host, Port: uint16(port), Database: database, User: "signin_owner", Password: roles["signin_owner"],
		RootCAPEM: ca, StartupTimeout: 30 * time.Second, MaxOpenConns: 4, MaxIdleConns: 2, ConnMaxLifetime: 5 * time.Minute, ConnMaxIdleTime: time.Minute,
	}
	cfg := identitybootstrap.Config{
		Database: owner, RuntimeRole: "signin_runtime", FounderRole: "signin_founder", LabelsRole: "signin_labels",
		Scope: scope, OrganizationCapacityID: mustID(), RecoveryKeys: set,
	}
	if _, err := identitybootstrap.InstallFresh(ctx, cfg); err != nil {
		return fmt.Errorf("install fresh: %w", err)
	}
	if _, err := identitybootstrap.EnableNativeMethods(ctx, cfg); err != nil {
		return fmt.Errorf("enable native methods: %w", err)
	}
	fmt.Println("provisioned company18 + combined19")

	// Local HTTPS identity for the account host.
	certPEM, keyPEM, err := selfSigned()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "host.crt"), certPEM, 0600); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	origin := "https://" + listener.Addr().String()
	mailbox := filepath.Join(dir, "mail")
	if err := os.MkdirAll(mailbox, 0700); err != nil {
		return err
	}
	sender, err := localcapture.NewDevelopmentTLS(mailbox, origin)
	if err != nil {
		return err
	}
	defer func() { _ = sender.Close() }()

	cursor := make([]byte, 32)
	if _, err := rand.Read(cursor); err != nil {
		return err
	}
	runtime := owner
	runtime.User = "signin_runtime"
	runtime.Password = roles["signin_runtime"]
	production := apphost.ProductionConfig{
		Database: runtime, InstallationID: scope.InstallationID, ApplicationID: scope.ApplicationID, EnvironmentID: scope.EnvironmentID,
		Origin: origin, CertificatePEM: certPEM, PrivateKeyPEM: keyPEM, RecoveryKeys: set,
		Directory: &apphost.DirectoryConfig{CursorKey: cursor}, Organization: &apphost.OrganizationConfig{},
		Issuer: &apphost.IssuerConfig{Clients: []apphost.IssuerClient{{
			ID: "prosody-ios", Name: "Prosody", Audience: origin + "/", Native: true,
			NativeReturnProfile: issuer.NativeReturnPrivateUseV1, RedirectURIs: []string{"run.prosody.prosody:/oauth/callback"},
		}}},
		EmailFrom: "noreply@prosody.chat", EmailSender: sender, Home: http.HandlerFunc(home),
		NativeMethods:    &apphost.NativeMethodsConfig{},
		AuthReturnPolicy: &authpassword.ReturnPolicy{Default: "/", Allowed: []string{"/"}},
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	defer serveCancel()
	prodHost, err := apphost.NewProduction(serveCtx, production)
	if err != nil {
		return fmt.Errorf("compose host: %w", err)
	}
	defer func() { _ = prodHost.Close() }()
	done := make(chan error, 1)
	go func() { done <- prodHost.Serve(serveCtx, listener) }()

	// Create one verified synthetic account through captured local mail.
	email := mustID().String() + "@example.invalid"
	password := "Synthetic qualification phrase 437!"
	if err := createAccount(ctx, origin, certPEM, mailbox, email, password); err != nil {
		return fmt.Errorf("create account: %w", err)
	}
	fmt.Println("=== QUALIFICATION HOST READY ===")
	fmt.Println("ORIGIN=" + origin)
	fmt.Println("EMAIL=" + email)
	fmt.Println("PASSWORD=" + password)
	fmt.Println("CLIENT_ID=prosody-ios REDIRECT_URI=run.prosody.prosody:/oauth/callback")
	fmt.Println("serving; press Ctrl-C to stop")
	// Serve until interrupted; the provisioning timeout above does not bound the
	// qualification session.
	sigCtx, stop := signal.NotifyContext(serveCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-done:
		return err
	case <-sigCtx.Done():
		return nil
	}
}

func home(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "<!doctype html><title>Prosody accounts</title><h1>Prosody account services</h1>")
}

func createAccount(ctx context.Context, origin string, certPEM []byte, mailbox, email, password string) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		return fmt.Errorf("cert pool")
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}, Jar: jar, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	form := func(method, path string, values url.Values) (*http.Response, []byte, error) {
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, origin+path, body)
		if err != nil {
			return nil, nil, err
		}
		if values != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
		return res, data, err
	}
	res, _, err := form("POST", "/signup", url.Values{"email": {email}, "password": {password}})
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusAccepted {
		return fmt.Errorf("signup status %d", res.StatusCode)
	}
	link, err := waitMail(ctx, mailbox, email, "/verify-email")
	if err != nil {
		return err
	}
	u, err := url.Parse(link)
	if err != nil {
		return err
	}
	if _, _, err := form("GET", u.RequestURI(), nil); err != nil {
		return err
	}
	res, _, err = form("POST", "/verify-email", url.Values{"challenge": {u.Query().Get("challenge")}, "token": {u.Query().Get("token")}})
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("verify status %d", res.StatusCode)
	}
	return nil
}

func waitMail(ctx context.Context, dir, recipient, path string) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		files, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		for _, entry := range files {
			b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return "", err
			}
			var capture struct{ Recipient, Text string }
			if json.Unmarshal(b, &capture) != nil {
				continue
			}
			if capture.Recipient != recipient {
				continue
			}
			first, _, _ := strings.Cut(capture.Text, "\n")
			if u, err := url.Parse(first); err == nil && u.Path == path {
				return first, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("verification mail not delivered")
}

func selfSigned() ([]byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "signinreturn qualification"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), nil
}

func mustID() uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		panic(err)
	}
	return id
}
