// Package identity manages the device identity key stored in peer.key. The key identifies the device
// to its sync peers, and the keys that sign the configuration chains are derived from it.
package identity

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/libp2p/go-libp2p/core/crypto"
)

const (
	// keyFileMode restricts the key file to its owner
	keyFileMode = 0o600
	// keyDirMode restricts a directory created for the key file to its owner
	keyDirMode = 0o700
	// windowsOS is the runtime.GOOS value for Windows, where POSIX permission bits do not apply
	windowsOS = "windows"
)

// LoadOrCreate loads the Ed25519 identity key from path, or generates and persists a new one if the
// file does not exist.
//
// ATTN: only a missing file leads to a new key. A file that exists but cannot be read or decoded is an
// error and is left untouched: replacing it would silently change the device identity and invalidate
// every configuration chain signed with keys derived from it.
func LoadOrCreate(path string) (crypto.PrivKey, error) {
	priv, err := load(path)
	if err == nil {
		return priv, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if err := create(path); err != nil {
		return nil, err
	}

	// Read back what is on disk: if another process created the key first, its key wins
	return load(path)
}

// load reads and decodes the identity key.
func load(path string) (crypto.PrivKey, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is derived from app config, not user input
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("could not read peer key: %w", err)
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("could not decode peer key: %w", err)
	}

	priv, err := crypto.UnmarshalPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("could not decode peer key: %w", err)
	}

	if err := restrict(path); err != nil {
		return nil, err
	}

	return priv, nil
}

// create generates a new identity key and persists it, unless a key file appeared in the meantime.
func create(path string) error {
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return fmt.Errorf("could not generate peer key: %w", err)
	}

	raw, err := crypto.MarshalPrivateKey(priv)
	if err != nil {
		return fmt.Errorf("could not marshal peer key: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, keyDirMode); err != nil {
		return fmt.Errorf("could not create peer key directory: %w", err)
	}

	// ATTN: the key is written to a temporary file and flushed before it gets its final name, so a
	// crash never leaves a partial key file, and the key is durable before anything is signed with it.
	// os.CreateTemp creates the file with owner-only permissions.
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("could not persist peer key: %w", err)
	}
	tmpPath := tmp.Name()

	_, writeErr := tmp.WriteString(base64.StdEncoding.EncodeToString(raw))
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if closeErr := tmp.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr == nil {
		writeErr = publish(tmpPath, path)
	}
	if writeErr != nil {
		return errors.Join(fmt.Errorf("could not persist peer key: %w", writeErr), removeIfExists(tmpPath))
	}

	return nil
}

// publish gives the temporary key file its final name without replacing an existing key file.
func publish(tmpPath, path string) error {
	// A hard link fails if the target exists, which a rename would silently overwrite
	err := os.Link(tmpPath, path)
	if err == nil || errors.Is(err, os.ErrExist) {
		return removeIfExists(tmpPath)
	}

	// Hard links are not available on every filesystem: fall back to a rename
	if _, statErr := os.Stat(path); statErr == nil {
		return removeIfExists(tmpPath)
	}
	return os.Rename(tmpPath, path)
}

// restrict makes sure the key file is accessible by its owner only.
func restrict(path string) error {
	if runtime.GOOS == windowsOS {
		return nil
	}

	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("could not inspect peer key: %w", err)
	}
	if info.Mode().Perm()&^keyFileMode == 0 {
		return nil
	}

	if err := os.Chmod(path, keyFileMode); err != nil {
		return fmt.Errorf("peer key %s is accessible by other users and could not be restricted: %w", path, err)
	}
	return nil
}

// removeIfExists removes a file, treating a missing one as success.
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
