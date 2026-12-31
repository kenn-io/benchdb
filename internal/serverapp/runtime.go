package serverapp

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"

	"go.kenn.io/benchdb/internal/buildinfo"
	"go.kenn.io/kit/daemon"
)

// publishRuntime writes a record of this process and the address it listens on
// to benchdb/runtime in the user's config directory, so that tools on the same
// computer can find the server. The record never holds a credential. The
// returned function removes it.
func publishRuntime(bound net.Addr, publicURL string) (func() error, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("locate config dir: %w", err)
	}
	public, err := url.Parse(publicURL)
	if err != nil {
		return nil, fmt.Errorf("parse base URL: %w", err)
	}
	// A server on every interface is recorded at its loopback address, which
	// is one that clients can dial.
	localURL, err := daemon.Endpoint{Network: daemon.NetworkTCP, Address: bound.String()}.LocalBaseURL()
	if err != nil {
		return nil, err
	}
	endpoint, err := daemon.ParseEndpoint(localURL, daemon.ParseEndpointOptions{})
	if err != nil {
		return nil, err
	}
	record := daemon.NewRuntimeRecord(buildinfo.Service, buildinfo.Version(), endpoint)
	record.Metadata = map[string]string{
		"base_path": public.Path,
		"base_url":  localURL + public.Path,
	}
	store := daemon.RuntimeStore{Dir: filepath.Join(configDir, "benchdb", "runtime")}
	return store.Publish(record, "")
}
