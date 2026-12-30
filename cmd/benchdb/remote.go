package main

import (
	"bytes"
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/atomicfile"

	"go.kenn.io/benchdb/sdk/go/benchdb"
)

const jsonDocumentLimit = 16 << 10

// remoteConfig is the server that commands use when neither --server nor
// BENCHDB_SERVER_URL names one. It says where tokens come from but holds none.
// `remote configure` reads this document, and remote.json stores it.
type remoteConfig struct {
	Version            int      `json:"version"`
	URL                string   `json:"url"`
	Certificate        string   `json:"certificate,omitempty"`
	CredentialProvider []string `json:"credential_provider,omitempty"`
}

// parseRemote checks a document and normalizes its URL. Its errors leave out
// the values, which can hold a password that does not belong there.
func parseRemote(data []byte) (*remoteConfig, error) {
	var remote remoteConfig
	if !decodeStrict(data, &remote) || remote.Version != 1 {
		return nil, errors.New("expected one JSON object with version 1 and url, optional certificate and credential_provider, and no null or blank values")
	}
	if err := remote.validate(); err != nil {
		return nil, err
	}
	return &remote, nil
}

// validate checks the settings and normalizes the URL.
func (r *remoteConfig) validate() error {
	var err error
	if r.URL, err = normalizeRemoteURL(r.URL); err != nil {
		return err
	}
	if strings.HasPrefix(r.URL, "http://") && (r.Certificate != "" || r.CredentialProvider != nil) {
		return errors.New("certificate and credential_provider need an https:// URL")
	}
	if r.Certificate != "" {
		if _, err := certificatePool(r.Certificate); err != nil {
			return err
		}
	}
	if argv := r.CredentialProvider; argv != nil && (len(argv) == 0 || strings.ContainsRune(strings.Join(argv, ""), 0)) {
		return errors.New("credential_provider must be a program and its arguments")
	}
	return nil
}

// decodeStrict decodes exactly one JSON document and refuses unknown fields,
// nulls, and blank strings, each of which would silently drop a setting.
func decodeStrict(data []byte, out any) bool {
	if json.Unmarshal(data, out, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.ReadToken()
		if err != nil {
			return errors.Is(err, io.EOF)
		}
		if token.Kind() == 'n' || (token.Kind() == '"' && strings.TrimSpace(token.String()) == "") {
			return false
		}
	}
}

// certificatePool trusts only the given certificates. pem.Decode skips what it
// cannot read, so each block is cut out and checked first: nothing else, such
// as a private key, may be saved with them.
func certificatePool(text string) (*x509.CertPool, error) {
	const begin, end = "-----BEGIN CERTIFICATE-----", "-----END CERTIFICATE-----"
	pool := x509.NewCertPool()
	for rest := strings.TrimSpace(text); rest != ""; {
		body, after, found := strings.Cut(rest, end)
		block, _ := pem.Decode([]byte(body + end))
		if !found || !strings.HasPrefix(body, begin) || strings.Count(body, "-----BEGIN ") != 1 || block == nil {
			return nil, errors.New("certificate must hold only PEM certificates")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("certificate holds an invalid X.509 certificate")
		}
		pool.AddCert(certificate)
		rest = strings.TrimSpace(after)
	}
	return pool, nil
}

// remotePath is next to the credentials file.
func remotePath() (string, error) {
	credentials, err := credentialsPathFn()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(credentials), "remote.json"), nil
}

// loadRemote returns the saved server, or nil when none is saved.
func loadRemote() (*remoteConfig, error) {
	path, err := remotePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read saved server: %w", err)
	}
	remote, err := parseRemote(data)
	if err != nil {
		return nil, fmt.Errorf("saved server %s: %w", path, err)
	}
	return remote, nil
}

func saveRemote(remote *remoteConfig) error {
	path, err := remotePath()
	if err != nil {
		return err
	}
	data, err := json.Marshal(remote, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	if err := atomicfile.WriteFile(path, append(data, '\n'), atomicfile.WithPrivate()); err != nil {
		return fmt.Errorf("save server: %w", err)
	}
	return nil
}

// normalizeRemoteURL gives equal URLs one spelling. It accepts HTTPS, and HTTP
// only for this computer, so that a token never crosses a network in cleartext.
// Its errors leave out the URL, which can hold a password.
func normalizeRemoteURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname()))) {
		return "", errors.New("the URL must start with https://, or with http:// for a server at 127.0.0.1, [::1], or localhost")
	}
	base := strings.TrimRight(u.Path, "/")
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.EscapedPath() != u.Path || (base != "" && path.Clean(base) != base) {
		return "", errors.New("the URL must have a clean, unescaped path and no credentials, query, or fragment")
	}
	defaultPort := map[string]string{"https": ":443", "http": ":80"}[u.Scheme]
	host := strings.TrimSuffix(strings.TrimSuffix(u.Host, defaultPort), ":")
	if before, after, hasZone := strings.Cut(host, "%"); hasZone {
		host = strings.ToLower(before) + "%" + after
	} else {
		host = strings.ToLower(host)
	}
	return (&url.URL{Scheme: u.Scheme, Host: host, Path: base}).String(), nil
}

func isLoopback(host string) bool {
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

// serverTarget is the server that one command talks to. The --server flag sets
// url, and resolve completes it before the command runs.
type serverTarget struct {
	url   string
	saved *remoteConfig // Set only when url is the saved URL.
}

// resolve picks --server, then BENCHDB_SERVER_URL, then the saved server. An empty
// --server is an error: a script with an unset variable must not reach another
// server than the one it meant.
func (s *serverTarget) resolve(cmd *cobra.Command) error {
	if s.url == "" {
		if cmd.Flags().Changed("server") {
			return commandUsageError(cmd, "--server is required, and the given value is empty")
		}
		s.url = os.Getenv("BENCHDB_SERVER_URL")
	}
	remote, err := loadRemote()
	if s.url != "" {
		// A file that cannot be read must not stop a command that names its
		// server. Without the file, no saved setting is used.
		if normalized, urlErr := normalizeRemoteURL(s.url); err == nil && urlErr == nil && remote != nil && normalized == remote.URL {
			s.saved = remote
		}
		return nil
	}
	if err != nil {
		return commandUsageError(cmd, "--server is required, because the saved server cannot be used: %s", err)
	}
	if remote == nil {
		return commandUsageError(cmd, "--server is required, unless you set BENCHDB_SERVER_URL or save a server with 'benchdb remote configure'")
	}
	s.url, s.saved = remote.URL, remote
	return nil
}

// tokenUse says when a command sends a token.
type tokenUse int

const (
	tokenNever     tokenUse = iota // The command signs in.
	tokenForRemote                 // BenchDB serves the read to anyone, but a saved server can sit behind a gateway that does not.
	tokenAlways
)

// connection is an open server and the Authorization value for its requests.
// The value is empty when a credential provider supplies it.
type connection struct {
	*benchdb.Client
	bearer string
}

// connect opens a resolved server. flagToken and BENCHDB_TOKEN override the
// saved credential provider.
func connect(server serverTarget, flagToken string, use tokenUse) (connection, error) {
	remote := server.saved
	transport := newCLITransport()
	httpClient := &http.Client{Transport: rateLimitWaiter{next: transport}}
	provided := false
	if remote != nil {
		if remote.Certificate != "" {
			roots, err := certificatePool(remote.Certificate)
			if err != nil {
				return connection{}, err
			}
			if transport.TLSClientConfig == nil {
				transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			transport.TLSClientConfig.RootCAs = roots
		}
		httpClient.CheckRedirect = refuseRedirect
		if use != tokenNever && remote.CredentialProvider != nil && cmp.Or(flagToken, os.Getenv("BENCHDB_TOKEN")) == "" {
			provided = true
			// The provider is outside the wait for a busy server, so that a read
			// gets one new token in all, not one after each wait. A gateway that
			// checks these tokens can answer 429 after the server has acted.
			httpClient.Transport = &providerTransport{
				next: rateLimitWaiter{next: transport, readsOnly: true}, argv: remote.CredentialProvider, endpoint: remote.URL,
			}
		}
	}

	var conn connection
	var err error
	if !provided && (use == tokenAlways || (use == tokenForRemote && remote != nil)) {
		if conn.bearer, err = resolveBearer(flagToken, server.url); err != nil {
			return connection{}, err
		}
	}
	if conn.Client, err = benchdb.NewHTTPClient(server.url, httpClient); err != nil {
		return connection{}, fmt.Errorf("create client: %w", err)
	}
	return conn, nil
}

func refuseRedirect(req *http.Request, _ []*http.Request) error {
	return fmt.Errorf("the saved server redirects to %s, and a request that can carry a token must not follow; save the address that answers", req.URL.Host)
}

func remoteCommand(stdout io.Writer) *cobra.Command {
	cmd := groupCommand("remote", "Save the server that commands use without --server.")
	cmd.AddCommand(
		remoteConfigureCommand(stdout),
		remoteShowCommand(stdout),
		remoteRemoveCommand(stdout),
	)
	return cmd
}

func remoteConfigureCommand(stdout io.Writer) *cobra.Command {
	var serverURL string
	var asJSON bool
	cmd := configureCommand(&cobra.Command{
		Use:   "configure",
		Short: "Save a server, replacing the one saved before.",
		Long: `Save the server at --url, or the settings in one JSON object of at most 16 KiB
on stdin:

  version              must be 1 (required)
  url                  base URL, including any path prefix (required)
  certificate          PEM text of the only certificates to trust for this server
  credential_provider  array of a program and its arguments; the program prints a
                       short-lived token and runs as your user

The URL must be https://. A server on this computer can use http:// when the
other two settings are missing. A setting that is missing is removed. Invalid
input exits with 2 and changes nothing.`,
		Example: `  benchdb remote configure --url https://bench.example.com
  benchdb remote configure < settings.json`,
		Args: noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			remote, err := readRemote(cmd, serverURL)
			if err != nil {
				return err
			}
			if err := saveRemote(remote); err != nil {
				return err
			}
			if asJSON {
				return writeRemoteJSON(stdout, remote)
			}
			_, err = fmt.Fprintf(stdout, "Saved %s\n", remote.URL)
			return err
		},
	})
	cmd.Flags().StringVar(&serverURL, "url", "", "base URL of the server, including any path prefix")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the saved settings as one line of JSON")
	return cmd
}

// readRemote returns valid settings from --url or stdin. It never waits for
// someone to type JSON at a terminal.
func readRemote(cmd *cobra.Command, serverURL string) (*remoteConfig, error) {
	stdin := cmd.InOrStdin()
	if cmd.Flags().Changed("url") {
		if hasInput(stdin) {
			return nil, commandUsageError(cmd, "give --url or JSON on stdin, not both")
		}
		remote := &remoteConfig{Version: 1, URL: serverURL}
		if err := remote.validate(); err != nil {
			return nil, commandUsageError(cmd, "--url: %s", err)
		}
		return remote, nil
	}
	if isTerminal(stdin) {
		return nil, commandUsageError(cmd, "--url is required, unless you pipe JSON settings to this command")
	}
	data, err := io.ReadAll(io.LimitReader(stdin, jsonDocumentLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	if len(data) > jsonDocumentLimit {
		return nil, commandUsageError(cmd, "the settings are longer than 16 KiB")
	}
	remote, err := parseRemote(data)
	if err != nil {
		return nil, commandUsageError(cmd, "%s", err)
	}
	return remote, nil
}

// isTerminal is also true for the null device, which has no settings either.
func isTerminal(in io.Reader) bool {
	file, ok := in.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// hasInput reports whether something is piped in. CI jobs and remote shells can
// leave a pipe open and send nothing, so it stops waiting after a second.
func hasInput(in io.Reader) bool {
	if isTerminal(in) {
		return false
	}
	found := make(chan bool, 1)
	go func() {
		n, _ := io.ReadFull(in, make([]byte, 1))
		found <- n > 0
	}()
	select {
	case yes := <-found:
		return yes
	case <-time.After(time.Second):
		return false
	}
}

func remoteShowCommand(stdout io.Writer) *cobra.Command {
	var asJSON bool
	cmd := configureCommand(&cobra.Command{
		Use:   "show",
		Short: "Show the saved server.",
		Args:  noArguments,
		RunE: func(*cobra.Command, []string) error {
			remote, err := loadRemote()
			if err != nil {
				return err
			}
			if asJSON {
				return writeRemoteJSON(stdout, remote)
			}
			if remote == nil {
				_, err := fmt.Fprintln(stdout, "No server is saved")
				return err
			}
			fmt.Fprintln(stdout, "URL:", remote.URL)
			if remote.Certificate != "" {
				fmt.Fprintln(stdout, "Trusts only the saved certificate")
			}
			if remote.CredentialProvider != nil {
				fmt.Fprintf(stdout, "Credential provider: %q\n", remote.CredentialProvider)
			}
			return nil
		},
	})
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one line of JSON")
	return cmd
}

func writeRemoteJSON(stdout io.Writer, remote *remoteConfig) error {
	status := struct {
		Version            int      `json:"version"`
		Configured         bool     `json:"configured"`
		URL                string   `json:"url,omitempty"`
		Certificate        string   `json:"certificate,omitempty"`
		CredentialProvider []string `json:"credential_provider,omitempty"`
	}{Version: 1}
	if remote != nil {
		status.Configured = true
		status.URL, status.Certificate, status.CredentialProvider = remote.URL, remote.Certificate, remote.CredentialProvider
	}
	return writeJSONLine(stdout, status)
}

func remoteRemoveCommand(stdout io.Writer) *cobra.Command {
	return configureCommand(&cobra.Command{
		Use:   "remove",
		Short: "Forget the saved server.",
		Args:  noArguments,
		RunE: func(*cobra.Command, []string) error {
			path, err := remotePath()
			if err != nil {
				return err
			}
			err = os.Remove(path)
			if errors.Is(err, fs.ErrNotExist) {
				_, err = fmt.Fprintln(stdout, "No server is saved")
				return err
			}
			if err != nil {
				return fmt.Errorf("remove saved server: %w", err)
			}
			_, err = fmt.Fprintln(stdout, "Removed the saved server")
			return err
		},
	})
}

func noArguments(cmd *cobra.Command, args []string) error {
	if len(args) != 0 {
		return commandUsageError(cmd, "unexpected argument %q", args[0])
	}
	return nil
}
