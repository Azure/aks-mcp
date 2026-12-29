package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// defaultStateDirectory anchors storage to the startup configuration's identity,
// not its contents. A private locator preserves an existing pre-upgrade ledger
// in place, so old and new processes still contend for the same OS lock.
func (r *Runtime) defaultStateDirectory() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", Error("state_unavailable", "cannot resolve operation state directory; configure state_dir")
	}
	root := filepath.Join(base, "aks-mcp", "operations")
	identity := r.settings.sourcePath
	if identity == "" {
		// Library callers have no stable file identity. Preserve configuration
		// isolation; they can opt into stable recovery using StateDir.
		return filepath.Join(root, r.operationBinding()[:24]), nil
	}
	sum := sha256.Sum256([]byte(identity))
	if strings.HasPrefix(identity, "startup:") {
		// Implicit startup is new and has no legacy ledger to migrate. Bind the
		// actual directory to its source paths, not to equal-looking contexts
		// from unrelated kubeconfigs. Scope changes keep this directory stable.
		return filepath.Join(root, "startup-"+hex.EncodeToString(sum[:12])), nil
	}
	dir := filepath.Join(root, "config-"+hex.EncodeToString(sum[:12]))
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err = os.Chmod(dir, 0700); err != nil { // #nosec G302 -- private directory requires owner execute.
		return "", err
	}
	ownerPath := filepath.Join(dir, ".location.owner")
	owner, err := acquireOperationOwner(ownerPath)
	if err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrProcessDone) {
			return "", Error("operation_store_busy", "another process is opening this configuration; close the other MCP client and retry")
		}
		return "", err
	}
	defer func() { _ = releaseOperationOwner(owner, ownerPath) }()
	locator := filepath.Join(dir, "location.json")
	var location struct {
		Legacy string `json:"legacy,omitempty"`
	}
	// The path is derived from the trusted startup configuration, never MCP input.
	file, err := os.Open(locator) // #nosec G304 -- private, operator-owned ledger locator.
	if err == nil {
		defer func() { _ = file.Close() }()
		dec := json.NewDecoder(io.LimitReader(file, 1024))
		dec.DisallowUnknownFields()
		var extra any
		if dec.Decode(&location) != nil || dec.Decode(&extra) != io.EOF {
			return "", Error("operation_store_corrupt", "invalid ledger location; preserve state and check operator configuration")
		}
		b, e := hex.DecodeString(location.Legacy)
		if e != nil || len(b) != 12 || hex.EncodeToString(b) != location.Legacy {
			return "", Error("operation_store_corrupt", "invalid legacy ledger location")
		}
		return filepath.Join(root, location.Legacy), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// Anchor the first configuration to the original directory even when it
	// is empty. An old process starting concurrently must acquire the same
	// operation lock before either version can dispatch a write.
	location.Legacy = r.operationBinding()[:24]
	data, err := json.Marshal(location)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".location-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err = replaceOperationFile(name, locator, dir); err != nil {
		return "", err
	}
	return filepath.Join(root, location.Legacy), nil
}
