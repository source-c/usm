package upgrade_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"apps.z7.ai/usm/internal/config"
	"apps.z7.ai/usm/internal/identity"
	"apps.z7.ai/usm/internal/usm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	usmsync "apps.z7.ai/usm/internal/sync"
)

const (
	// dataEnv names the data directory (the ".usm" directory itself) to rehearse the upgrade on.
	// ATTN: the directory is only read. Everything runs on a copy made in a temporary directory.
	dataEnv = "USM_UPGRADE_DATA"
	// passwordsEnv optionally lists vault passwords as "vault=password,vault=password", which also
	// rehearses unlocking every vault and upgrading its key.
	passwordsEnv = "USM_UPGRADE_PASSWORDS"

	storageDirName = "storage"
	catalogueDir   = "config/configs/vault-catalogue"
)

// copyDataDir copies the regular files of src into dst, skipping sockets, locks and other special files.
func copyDataDir(t *testing.T, src, dst string) {
	t.Helper()

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // rehearsal source chosen by the developer
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	require.NoError(t, err)
}

// snapshot returns the SHA-256 of every regular file under dir, by relative path.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()

	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // test path
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	require.NoError(t, err)
	return files
}

// latestCatalogueBeforeUpgrade reads the newest stored catalogue version straight from disk, without
// going through any library, so it reflects exactly what the earlier version left behind.
func latestCatalogueBeforeUpgrade(t *testing.T, root string) (map[string]*usm.VaultEntry, int) {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(catalogueDir)))
	if os.IsNotExist(err) {
		return nil, 0
	}
	require.NoError(t, err)

	latest := 0
	for _, entry := range entries {
		var version int
		if _, err := fmt.Sscanf(entry.Name(), "v%d.json", &version); err == nil && version > latest {
			latest = version
		}
	}
	if latest == 0 {
		return nil, 0
	}

	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(catalogueDir), fmt.Sprintf("v%d.json", latest))) //nolint:gosec // test path
	require.NoError(t, err)

	stored := struct {
		Content map[string]*usm.VaultEntry `json:"content"`
	}{}
	require.NoError(t, json.Unmarshal(data, &stored))
	return stored.Content, latest
}

// parsePasswords decodes "vault=password,vault=password".
func parsePasswords(t *testing.T, value string) map[string]string {
	t.Helper()

	passwords := map[string]string{}
	for _, pair := range strings.Split(value, ",") {
		if pair == "" {
			continue
		}
		name, password, found := strings.Cut(pair, "=")
		require.True(t, found, "%s must look like vault=password,vault=password", passwordsEnv)
		passwords[name] = password
	}
	return passwords
}

// loadAllItems decrypts every item of a vault and returns them as JSON, by item ID.
func loadAllItems(t *testing.T, storage usm.Storage, vault *usm.Vault) map[string]string {
	t.Helper()

	items := map[string]string{}
	for _, byID := range vault.ItemMetadata {
		for id, meta := range byID {
			item, err := storage.LoadItem(vault, meta)
			require.NoError(t, err, "item %q must decrypt", meta.Name)
			encoded, err := json.Marshal(item)
			require.NoError(t, err)
			items[id] = string(encoded)
		}
	}
	return items
}

// TestUpgradeRehearsal runs this version over a copy of a data directory written by an earlier one.
//
//	USM_UPGRADE_DATA=/path/to/.usm go test ./internal/upgrade/ -run TestUpgradeRehearsal -v
func TestUpgradeRehearsal(t *testing.T) {
	source := os.Getenv(dataEnv)
	if source == "" {
		t.Skipf("set %s to a data directory to rehearse the upgrade on a copy of it", dataEnv)
	}

	sourceBefore := snapshot(t, source)
	t.Cleanup(func() {
		assert.Equal(t, sourceBefore, snapshot(t, source), "the source data directory must not be modified")
	})

	home := t.TempDir()
	root := filepath.Join(home, ".usm")
	copyDataDir(t, source, root)

	ctx := context.Background()

	vaultDataBefore := snapshot(t, filepath.Join(root, storageDirName))
	peerKeyBefore, peerKeyErr := os.ReadFile(filepath.Join(root, usm.PeerKeyFileName)) //nolint:gosec // test path
	catalogueBefore, chainVersionBefore := latestCatalogueBeforeUpgrade(t, root)

	storage, err := usm.NewOSStorageRooted(home)
	require.NoError(t, err)
	require.Equal(t, root, storage.Root())

	// --- application state and preferences
	appState, err := storage.LoadAppState()
	require.NoError(t, err, "usm.json must load")
	require.NotNil(t, appState.Preferences)
	t.Logf("sync mode: %q, catalogue entries in usm.json: %d", appState.Preferences.Sync.Mode, len(appState.VaultCatalogue))

	vaults, err := storage.Vaults()
	require.NoError(t, err)
	sort.Strings(vaults)
	t.Logf("vault directories: %v", vaults)

	// --- trusted peers
	trustStore, err := usmsync.NewTrustStore(storage.TrustedPeersPath())
	require.NoError(t, err, "trusted peers must load")
	t.Logf("trusted peers: %d", len(trustStore.List()))

	// --- device identity
	if peerKeyErr == nil {
		_, err = identity.LoadOrCreate(storage.PeerKeyPath())
		require.NoError(t, err, "the existing peer key must load")
	}

	// --- signed catalogue chain: what a launch with sync enabled, or enabling sync, does
	catMgr, err := config.OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err, "the catalogue chain must be adopted and verify")
	require.NoError(t, catMgr.VerifyIntegrity(ctx))

	if peerKeyErr == nil {
		peerKeyAfter, err := os.ReadFile(storage.PeerKeyPath())
		require.NoError(t, err)
		assert.Equal(t, peerKeyBefore, peerKeyAfter, "the device identity must not change: peers would have to be paired again")
	}

	catalogueAfter, err := catMgr.LoadCatalogue(ctx)
	require.NoError(t, err)

	// A chain the earlier version left broken is set aside and rebuilt from usm.json
	setAside, err := filepath.Glob(filepath.Join(root, "config.unverified-*"))
	require.NoError(t, err)
	if len(setAside) > 0 {
		t.Logf("the existing catalogue chain could not be verified: set aside as %s and rebuilt", filepath.Base(setAside[0]))
		assert.Len(t, catalogueAfter, len(appState.VaultCatalogue), "the rebuilt catalogue must cover every vault known to usm.json")
		for name := range appState.VaultCatalogue {
			assert.Contains(t, catalogueAfter, name)
		}
		assert.Len(t, snapshot(t, setAside[0]), len(snapshot(t, filepath.Join(source, "config"))), "the set-aside chain must keep every file")
	} else if chainVersionBefore > 0 {
		expected, err := json.Marshal(catalogueBefore)
		require.NoError(t, err)
		actual, err := json.Marshal(catalogueAfter)
		require.NoError(t, err)
		assert.JSONEq(t, string(expected), string(actual), "adoption must not change the catalogue")
		assert.Equal(t, uint64(chainVersionBefore), catMgr.GetChainVersion(ctx), "adoption must not add versions") //nolint:gosec // small positive number
		t.Logf("catalogue chain: %d versions adopted and verified", chainVersionBefore)
	}

	assert.Equal(t, vaultDataBefore, snapshot(t, filepath.Join(root, storageDirName)), "opening the catalogue must not touch vault data")

	// --- a second launch
	catMgr, err = config.OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err, "the second launch must accept what the first one signed")

	// --- vaults: unlock, read everything, upgrade the key, read everything again
	passwords := parsePasswords(t, os.Getenv(passwordsEnv))
	if len(passwords) == 0 {
		t.Logf("set %s to also rehearse unlocking the vaults and upgrading their keys", passwordsEnv)
	}
	for name, password := range passwords {
		t.Run("vault "+name, func(t *testing.T) {
			key, err := storage.LoadVaultKey(name, password)
			require.NoError(t, err, "the vault key must unlock with its password")

			vault, err := storage.LoadVault(name, key)
			require.NoError(t, err)
			itemsBefore := loadAllItems(t, storage, vault)
			t.Logf("%d items readable, post-quantum key: %v", len(itemsBefore), key.PostQuantum())

			upgraded, err := storage.UpgradeVaultKey(vault, password)
			require.NoError(t, err)
			require.True(t, upgraded.Key().PostQuantum())

			reloadedKey, err := storage.LoadVaultKey(name, password)
			require.NoError(t, err, "the same password must unlock the upgraded vault")
			require.True(t, reloadedKey.PostQuantum())
			reloaded, err := storage.LoadVault(name, reloadedKey)
			require.NoError(t, err)

			assert.Equal(t, itemsBefore, loadAllItems(t, storage, reloaded), "every item must survive the key upgrade unchanged")
			assert.Equal(t, vault.Created, reloaded.Created)

			// The catalogue chain follows the re-key and stays valid
			require.NoError(t, catMgr.VerifyIntegrity(ctx))
			catalogue, err := catMgr.LoadCatalogue(ctx)
			require.NoError(t, err)
			require.Contains(t, catalogue, name)
			assert.Equal(t, reloadedKey.Fingerprint(), catalogue[name].KeyFingerprint)
		})
	}

	// --- and one more launch after all of that
	_, err = config.OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err)
}
