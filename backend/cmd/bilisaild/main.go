package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/CKopoer/BiliSail/backend/extensionbridge"
	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const serviceVersion = "0.1.0"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "token" {
		if err := printNewToken(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	listen := flag.String("listen", envOr("BILISAIL_LISTEN", "127.0.0.1:8420"), "HTTP listen address")
	dbPath := flag.String("db", os.Getenv("BILISAIL_DB"), "SQLite database path")
	tlsCert := flag.String("tls-cert", os.Getenv("BILISAIL_TLS_CERT"), "TLS certificate for non-loopback listening")
	tlsKey := flag.String("tls-key", os.Getenv("BILISAIL_TLS_KEY"), "TLS private key for non-loopback listening")
	flag.Parse()
	useManagedExtension := os.Getenv("BILISAIL_MANAGED_EXTENSION") == "1"
	if useManagedExtension && (*listen != managedExtensionAddress || *tlsCert != "" || *tlsKey != "") {
		return errors.New("managed extension requires HTTP on " + managedExtensionAddress)
	}
	if *dbPath == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("resolve user config directory: %w", err)
		}
		*dbPath = filepath.Join(configDir, "BiliSail", "backend", "runtime.sqlite")
	}

	if isTLSRequired(*listen) {
		if *tlsCert == "" || *tlsKey == "" {
			return errors.New("non-loopback listen addresses require --tls-cert and --tls-key")
		}
	} else if (*tlsCert == "") != (*tlsKey == "") {
		return errors.New("--tls-cert and --tls-key must be supplied together")
	}
	token := os.Getenv("BILISAIL_API_TOKEN")
	principalID := strings.TrimSpace(os.Getenv("BILISAIL_PRINCIPAL_ID"))
	allowedSources := splitList(os.Getenv("BILISAIL_ALLOWED_SOURCES"))
	if token == "" {
		return errors.New("BILISAIL_API_TOKEN is required; run bilisaild token to generate one")
	}
	principal := sourceapi.Principal{
		ID: principalID, AllowedSources: allowedSources, RecommendationProfile: true,
	}
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		return fmt.Errorf("configure API authentication: %w", err)
	}
	var extension *auth.Extension
	var cookieImport *managedCookieImport
	extensionOrigin := ""
	if record := os.Getenv("BILISAIL_EXTENSION_DEVICE_RECORD"); record != "" && !useManagedExtension {
		extensionSource := os.Getenv("BILISAIL_EXTENSION_SOURCE")
		if !principal.AllowsSource(extensionSource) {
			return errors.New("extension source is outside the API principal's source scope")
		}
		extensionOrigin = os.Getenv("BILISAIL_EXTENSION_ORIGIN")
		extensionEpoch := os.Getenv("BILISAIL_EXTENSION_SESSION_EPOCH")
		extensionAccount := os.Getenv("BILISAIL_EXTENSION_ACCOUNT")
		extension, err = auth.NewExtension(auth.ExtensionConfig{
			Record: record, Origin: extensionOrigin,
			PrincipalID: principalID, SourceID: extensionSource, AccountID: extensionAccount,
			SessionEpoch: extensionEpoch, RequireActivation: extensionEpoch != "",
		}, token, time.Now)
		if err != nil {
			return fmt.Errorf("configure extension pairing: %w", err)
		}
		if extensionEpoch != "" && !isTLSRequired(*listen) && *tlsCert == "" {
			cookieImport = newManagedCookieImport(extension, extensionAccount, os.Stdout)
		}
	}
	store, err := sqlite.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("open runtime database: %w", err)
	}
	defer store.Close()

	serviceContext, cancelService := context.WithCancel(context.Background())
	defer cancelService()
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: serviceVersion})
	var extensionOptions *extensionbridge.Options
	if extension != nil {
		extensionOptions = &extensionbridge.Options{
			Pairing: extension, Repository: store, Origin: extensionOrigin, Context: serviceContext,
		}
		if cookieImport != nil {
			extensionOptions.CookieHandoff = cookieImport
			extensionOptions.CookieRequests = cookieImport.requests
		}
	}
	if err := registerProductRoutes(serviceContext, mux, store, authenticator, principal, time.Now(), extensionOptions); err != nil {
		return fmt.Errorf("register product routes: %w", err)
	}
	handler := extension.WithCORS(mux)
	var managed *managedExtension
	if useManagedExtension {
		if !principal.AllowsSource("bilibili") {
			return errors.New("managed extension requires the bilibili source scope")
		}
		managed = newManagedExtension(serviceContext, store, authenticator, principal.ID, token, os.Stdout)
		managed.register(mux)
		handler = managed.withBridge(mux)
		defer managed.close()
	}
	server := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       90 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return serviceContext
		},
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}
	serveErrors := make(chan error, 1)
	go func() {
		if *tlsCert != "" {
			serveErrors <- server.ServeTLS(listener, *tlsCert, *tlsKey)
			return
		}
		serveErrors <- server.Serve(listener)
	}()
	log.Printf("BiliSail Go service %s listening on %s", serviceVersion, listener.Addr())
	if _, err := fmt.Fprintf(os.Stdout, "BILISAIL_READY %s\n", listener.Addr()); err != nil {
		_ = listener.Close()
		return fmt.Errorf("publish local service readiness: %w", err)
	}

	signalContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	shutdownRequests := make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			command, id, _ := strings.Cut(scanner.Text(), " ")
			if command == "BILISAIL_SHUTDOWN" {
				close(shutdownRequests)
				return
			}
			if managed != nil {
				managed.command(command, id)
				continue
			}
			switch command {
			case "BILISAIL_ACTIVATE_EXTENSION":
				extension.Activate()
			case "BILISAIL_DEACTIVATE_EXTENSION":
				extension.Deactivate()
			default:
				cookieImport.command(command, id)
			}
		}
	}()
	select {
	case err := <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-signalContext.Done():
	case <-shutdownRequests:
	}
	cancelService()
	shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdownContext); err != nil {
		_ = server.Close()
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	if err := <-serveErrors; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func printNewToken() error {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return fmt.Errorf("generate API token: %w", err)
	}
	_, err := fmt.Fprintln(os.Stdout, hex.EncodeToString(token[:]))
	return err
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func splitList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		value := strings.TrimSpace(part)
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

func isTLSRequired(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}
