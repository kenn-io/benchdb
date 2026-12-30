package main

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/atomicfile"

	"go.kenn.io/benchdb/sdk/go/benchdb"
)

// remoteConfig is the server that commands use when --server is not given. It
// names where credentials come from but holds none.
type remoteConfig struct {
	URL                string              `json:"url"`
	CACert             string              `json:"ca_cert,omitempty"`
	CredentialProvider *credentialProvider `json:"credential_provider,omitempty"`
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
	var remote remoteConfig
	if err := json.Unmarshal(data, &remote); err != nil {
		return nil, fmt.Errorf("parse saved server %s: %w", path, err)
	}
	if remote.URL, err = normalizeRemoteURL(remote.URL); err != nil {
		return nil, fmt.Errorf("saved server %s: %w", path, err)
	}
	return &remote, nil
}

func saveRemote(remote remoteConfig) error {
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

// normalizeRemoteURL accepts only HTTPS, so that a token never travels in
// cleartext, and gives equal URLs one spelling. Its errors leave out the URL,
// which can hold a password.
func normalizeRemoteURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", errors.New("the URL must be an absolute https:// URL")
	}
	base := strings.TrimRight(u.Path, "/")
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.EscapedPath() != u.Path || (base != "" && path.Clean(base) != base) {
		return "", errors.New("the URL must have a clean, unescaped path and no credentials, query, or fragment")
	}
	host := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(u.Host), ":443"), ":")
	return "https://" + host + base, nil
}

// defaultServer fills in the saved server when --server was not given. An empty
// --server is an error: a script with an unset variable must not reach another
// server than the one it meant.
func defaultServer(cmd *cobra.Command, server *string) error {
	if *server != "" {
		return nil
	}
	if cmd.Flags().Changed("server") {
		return commandUsageError(cmd, "--server is required, and the given value is empty")
	}
	remote, err := loadRemote()
	if err != nil {
		return commandUsageError(cmd, "--server is required, because the saved server cannot be used: %s", err)
	}
	if remote == nil {
		return commandUsageError(cmd, "--server is required, unless you save a server with 'benchdb remote configure'")
	}
	*server = remote.URL
	return nil
}

// savedRemote returns the saved settings only when server is the saved URL.
// A file that cannot be read counts as no settings: it must not stop a command
// that names its server, and without it no saved credential is used.
func savedRemote(server string) *remoteConfig {
	remote, err := loadRemote()
	if err != nil || remote == nil {
		return nil
	}
	if normalized, err := normalizeRemoteURL(server); err != nil || normalized != remote.URL {
		return nil
	}
	return remote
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

// connect opens server. The saved certificate and credential provider apply
// only when server is the saved URL, and flagToken and BENCHDB_TOKEN override
// the provider.
func connect(server, flagToken string, use tokenUse) (connection, error) {
	remote := savedRemote(server)
	transport := newCLITransport()
	var next http.RoundTripper = transport
	httpClient := &http.Client{}
	provided := false
	if remote != nil {
		if err := trustCACert(transport, remote.CACert); err != nil {
			return connection{}, err
		}
		httpClient.CheckRedirect = refuseRedirect
		if use != tokenNever && remote.CredentialProvider != nil && cmp.Or(flagToken, os.Getenv("BENCHDB_TOKEN")) == "" {
			provided = true
			next = &providerTransport{next: transport, provider: *remote.CredentialProvider, endpoint: remote.URL}
		}
	}
	// The wait for a busy server is outside the provider, so that a request
	// sent after a long wait gets a token that is still valid.
	httpClient.Transport = rateLimitWaiter{next: next}

	var conn connection
	var err error
	if !provided && (use == tokenAlways || (use == tokenForRemote && remote != nil)) {
		if conn.bearer, err = resolveBearer(flagToken, server); err != nil {
			return connection{}, err
		}
	}
	if conn.Client, err = benchdb.NewHTTPClient(server, httpClient); err != nil {
		return connection{}, fmt.Errorf("create client: %w", err)
	}
	return conn, nil
}

func refuseRedirect(req *http.Request, _ []*http.Request) error {
	return fmt.Errorf("the saved server redirects to %s, and a request that can carry a token must not follow; save the address that answers", req.URL.Host)
}

// trustCACert makes the certificates in a PEM file the only trusted roots.
func trustCACert(transport *http.Transport, file string) error {
	if file == "" {
		return nil
	}
	pem, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read CA certificate: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s holds no PEM certificate", file)
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.RootCAs = roots
	return nil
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
	var remote remoteConfig
	var provider credentialProvider
	cmd := configureCommand(&cobra.Command{
		Use:   "configure",
		Short: "Save a server, replacing the one saved before.",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if remote.URL == "" {
				return commandUsageError(cmd, "--url is required")
			}
			if provider.Command == "" && len(provider.Args) > 0 {
				return commandUsageError(cmd, "--credential-provider-arg requires --credential-provider")
			}
			var err error
			if remote.URL, err = normalizeRemoteURL(remote.URL); err != nil {
				return commandUsageError(cmd, "--url: %s", err)
			}
			// Save absolute paths, so that commands work from any directory.
			if remote.CACert != "" {
				if err := trustCACert(&http.Transport{}, remote.CACert); err != nil {
					return err
				}
				if remote.CACert, err = filepath.Abs(remote.CACert); err != nil {
					return err
				}
			}
			if provider.Command != "" {
				if provider.Command, err = exec.LookPath(provider.Command); err != nil {
					return fmt.Errorf("find credential provider: %w", err)
				}
				if provider.Command, err = filepath.Abs(provider.Command); err != nil {
					return err
				}
				remote.CredentialProvider = &provider
			}
			if err := saveRemote(remote); err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "Saved %s\n", remote.URL)
			return err
		},
	})
	cmd.Flags().StringVar(&remote.URL, "url", "", "https:// base URL of the server, including any path prefix (required)")
	cmd.Flags().StringVar(&remote.CACert, "ca-cert", "", "PEM file with the only CA certificates to trust for this server")
	cmd.Flags().StringVar(&provider.Command, "credential-provider", "", "program that prints a short-lived token for this server")
	cmd.Flags().StringArrayVar(&provider.Args, "credential-provider-arg", nil, "argument for the credential provider (repeat it for several)")
	return cmd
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
			if remote == nil {
				return errors.New("no server is saved")
			}
			if asJSON {
				return writeJSONLine(stdout, remote)
			}
			fmt.Fprintln(stdout, "URL:", remote.URL)
			if remote.CACert != "" {
				fmt.Fprintln(stdout, "CA certificate:", remote.CACert)
			}
			if provider := remote.CredentialProvider; provider != nil {
				fmt.Fprintf(stdout, "Credential provider: %q\n", append([]string{provider.Command}, provider.Args...))
			}
			return nil
		},
	})
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one line of JSON")
	return cmd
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
