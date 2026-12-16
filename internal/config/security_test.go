package config

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"apps.z7.ai/usm/internal/identity"
	"apps.z7.ai/usm/internal/usm"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/source-c/viracochan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const legacyCatalogueFixture = "viracochan-v0.1.1-catalogue"

// prepareTestSigner returns a signer whose keys live outside storagePath, adopting any chain already there.
func prepareTestSigner(t *testing.T, storagePath string) *viracochan.Signer {
	t.Helper()

	signer, err := PrepareSigner(context.Background(), filepath.Join(t.TempDir(), usm.PeerKeyFileName), storagePath)
	require.NoError(t, err)

	return signer
}

// catalogueVersionPath returns the path of a stored catalogue version file.
func catalogueVersionPath(storagePath string, version string) string {
	return filepath.Join(storagePath, "configs", catalogueConfigID, version+".json")
}

// readStoredConfig reads a stored version file.
func readStoredConfig(t *testing.T, path string) *viracochan.Config {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // test path
	require.NoError(t, err)

	cfg := &viracochan.Config{}
	require.NoError(t, json.Unmarshal(data, cfg))

	return cfg
}

// writeStoredConfig overwrites a stored version file.
func writeStoredConfig(t *testing.T, path string, cfg *viracochan.Config) {
	t.Helper()

	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// tamperStoredVersion applies tamper to a stored version the way someone with write access to the
// storage would: both to the version file and to its copy in the journal, which is what the latest
// state is rebuilt from.
func tamperStoredVersion(t *testing.T, storagePath, id string, version uint64, tamper func(t *testing.T, cfg *viracochan.Config)) {
	t.Helper()

	versionPath := filepath.Join(storagePath, "configs", id, fmt.Sprintf("v%d.json", version))
	cfg := readStoredConfig(t, versionPath)
	tamper(t, cfg)
	writeStoredConfig(t, versionPath, cfg)

	journalPath := filepath.Join(storagePath, "journal.jsonl")
	data, err := os.ReadFile(journalPath) //nolint:gosec // test path
	require.NoError(t, err)

	var rewritten bytes.Buffer
	found := false
	for line := range bytes.Lines(data) {
		entry := &viracochan.JournalEntry{}
		require.NoError(t, json.Unmarshal(line, entry))
		if entry.ID == id && entry.Version == version {
			entry.CS = cfg.Meta.CS
			entry.PrevCS = cfg.Meta.PrevCS
			entry.Time = cfg.Meta.Time
			entry.Config = cfg
			found = true
		}
		encoded, err := json.Marshal(entry)
		require.NoError(t, err)
		rewritten.Write(encoded)
		rewritten.WriteByte('\n')
	}
	require.True(t, found, "journal entry to tamper with not found")
	require.NoError(t, os.WriteFile(journalPath, rewritten.Bytes(), 0o600))
}

func TestPrepareSigner_DerivesHybridKeysFromPeerKey(t *testing.T) {
	ctx := context.Background()
	storagePath := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "nested", usm.PeerKeyFileName)

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	assert.True(t, signer.PostQuantum())
	assert.Contains(t, signer.PublicKey(), "+mldsa65:", "public key must require both signatures")

	peerKey, err := identity.LoadOrCreate(keyPath)
	require.NoError(t, err, "the device identity must be created on first use")

	derived, err := deriveSigner(peerKey)
	require.NoError(t, err)
	assert.Equal(t, signer.PublicKey(), derived.PublicKey(), "the signer must be derived from the peer key")

	marker, err := os.ReadFile(filepath.Join(filepath.Dir(keyPath), adoptionMarkerFileName)) //nolint:gosec // test path
	require.NoError(t, err, "adoption must be recorded next to the peer key")
	assert.Equal(t, signer.PublicKey()+"\n", string(marker))

	entries, err := os.ReadDir(filepath.Dir(keyPath))
	require.NoError(t, err)
	assert.Len(t, entries, 2, "only the peer key and the adoption marker are stored")

	again, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)
	assert.Equal(t, signer.PublicKey(), again.PublicKey(), "keys must be stable across runs")
}

func TestDeriveSigner_IsDeterministicAndSeparated(t *testing.T) {
	// ATTN: this pins the derivation. If it fails, existing chains can no longer be verified.
	seed := bytes.Repeat([]byte{0x42}, ed25519.SeedSize)
	peerKey, err := crypto.UnmarshalEd25519PrivateKey(ed25519.NewKeyFromSeed(seed))
	require.NoError(t, err)

	signer, err := deriveSigner(peerKey)
	require.NoError(t, err)

	schnorrPublicKey, _, found := strings.Cut(signer.PublicKey(), "+")
	require.True(t, found)
	assert.Equal(t, "12071e277f2520e40b8e78edf26fc0d0aacc267a6293f76202571076034a4297", schnorrPublicKey)

	otherKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	other, err := deriveSigner(otherKey)
	require.NoError(t, err)
	assert.NotEqual(t, signer.PublicKey(), other.PublicKey(), "different identities must give different signers")

	// The derived keys must not expose the identity key itself
	raw, err := peerKey.Raw()
	require.NoError(t, err)
	assert.NotContains(t, signer.PublicKey(), hex.EncodeToString(raw[ed25519.SeedSize:]))
}

func TestDeriveSigner_RejectsUnsupportedKeys(t *testing.T) {
	_, err := deriveSigner(nil)
	require.Error(t, err)

	secpKey, _, err := crypto.GenerateSecp256k1Key(rand.Reader)
	require.NoError(t, err)
	_, err = deriveSigner(secpKey)
	require.Error(t, err)
}

func TestPrepareSigner_RejectsBrokenKeyFile(t *testing.T) {
	ctx := context.Background()

	tests := map[string]string{
		"not base64": "not base64 !!!",
		"not a key":  "aGVsbG8gd29ybGQ=",
	}

	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)
			require.NoError(t, os.WriteFile(keyPath, []byte(content), 0o600))

			_, err := PrepareSigner(ctx, keyPath, t.TempDir())
			require.Error(t, err)

			data, err := os.ReadFile(keyPath) //nolint:gosec // test path
			require.NoError(t, err)
			assert.Equal(t, content, string(data), "a damaged identity must never be replaced")
		})
	}
}

func TestPrepareSigner_HonoursContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)
	_, err := PrepareSigner(ctx, keyPath, t.TempDir())
	require.ErrorIs(t, err, context.Canceled)

	_, statErr := os.Stat(keyPath)
	assert.True(t, os.IsNotExist(statErr), "no keys must be created for a cancelled call")
}

func TestNewManagers_RequirePostQuantumSigner(t *testing.T) {
	schnorrOnly, err := viracochan.NewSigner()
	require.NoError(t, err)

	_, err = NewCatalogueManager(t.TempDir(), nil)
	require.ErrorIs(t, err, ErrSignerRequired)

	_, err = NewCatalogueManager(t.TempDir(), schnorrOnly)
	require.ErrorIs(t, err, ErrSignerRequired)

	_, err = NewManager(t.TempDir(), nil)
	require.ErrorIs(t, err, ErrSignerRequired)
}

func TestCatalogueManager_WritesHybridSignedVersions(t *testing.T) {
	ctx := context.Background()
	storagePath := t.TempDir()
	signer := prepareTestSigner(t, storagePath)

	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)

	meta, err := cm.StoreCatalogue(ctx, map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 1}})
	require.NoError(t, err)

	assert.Equal(t, viracochan.ChecksumSHA512, meta.CSAlg)
	assert.Len(t, meta.CS, 128, "SHA-512 checksum is 64 bytes, hex-encoded")

	stored := readStoredConfig(t, catalogueVersionPath(storagePath, "v1"))
	algorithms := make([]string, 0, len(stored.Meta.Signatures))
	for _, sig := range stored.Meta.Signatures {
		algorithms = append(algorithms, sig.Alg)
	}
	assert.ElementsMatch(t, []string{viracochan.SignatureAlgorithmSchnorrV3, viracochan.SignatureAlgorithmMLDSA65}, algorithms)
	require.NoError(t, viracochan.VerifyConfigSignature(stored, signer.PublicKey()))

	require.NoError(t, cm.VerifyIntegrity(ctx))
}

func TestCatalogueManager_VerifyIntegrityOnMissingChain(t *testing.T) {
	storagePath := t.TempDir()

	cm, err := NewCatalogueManager(storagePath, prepareTestSigner(t, storagePath))
	require.NoError(t, err)

	require.NoError(t, cm.VerifyIntegrity(context.Background()))
}

func TestCatalogueManager_RejectsTamperedChain(t *testing.T) {
	ctx := context.Background()

	foreign, err := viracochan.NewHybridSigner()
	require.NoError(t, err)

	tests := map[string]struct {
		tamper  func(t *testing.T, cfg *viracochan.Config)
		wantErr error
	}{
		"signatures stripped": {
			tamper: func(_ *testing.T, cfg *viracochan.Config) {
				cfg.Meta.Signatures = nil
			},
			wantErr: viracochan.ErrSignatureRequired,
		},
		"post-quantum signature stripped": {
			tamper: func(_ *testing.T, cfg *viracochan.Config) {
				kept := cfg.Meta.Signatures[:0]
				for _, sig := range cfg.Meta.Signatures {
					if sig.Alg != viracochan.SignatureAlgorithmMLDSA65 {
						kept = append(kept, sig)
					}
				}
				cfg.Meta.Signatures = kept
			},
			wantErr: viracochan.ErrSignatureRequired,
		},
		"content replaced and re-signed by a foreign key": {
			tamper: func(t *testing.T, cfg *viracochan.Config) {
				// A fully consistent forgery: valid checksum, valid hybrid signatures, wrong keys
				forged := &viracochan.Config{
					Meta:    viracochan.Meta{CSAlg: cfg.Meta.CSAlg},
					Content: json.RawMessage(`{"evil":{"name":"evil","version":99}}`),
				}
				require.NoError(t, forged.UpdateMeta())
				require.NoError(t, foreign.Sign(forged))
				*cfg = *forged
			},
		},
		"content replaced, signatures kept": {
			tamper: func(_ *testing.T, cfg *viracochan.Config) {
				cfg.Content = json.RawMessage(`{"evil":{"name":"evil","version":99}}`)
			},
		},
		"content replaced, checksum recomputed, signatures kept": {
			tamper: func(t *testing.T, cfg *viracochan.Config) {
				signatures := cfg.Meta.Signatures
				forged := &viracochan.Config{
					Meta:    viracochan.Meta{CSAlg: cfg.Meta.CSAlg},
					Content: json.RawMessage(`{"evil":{"name":"evil","version":99}}`),
				}
				require.NoError(t, forged.UpdateMeta())
				forged.Meta.Signatures = signatures
				*cfg = *forged
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			storagePath := t.TempDir()
			keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

			signer, err := PrepareSigner(ctx, keyPath, storagePath)
			require.NoError(t, err)
			cm, err := NewCatalogueManager(storagePath, signer)
			require.NoError(t, err)
			_, err = cm.StoreCatalogue(ctx, map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 1}})
			require.NoError(t, err)

			tamperStoredVersion(t, storagePath, catalogueConfigID, 1, tt.tamper)

			// A new start: the keys already exist, so nothing is adopted
			signer, err = PrepareSigner(ctx, keyPath, storagePath)
			require.NoError(t, err)
			cm, err = NewCatalogueManager(storagePath, signer)
			require.NoError(t, err)

			catalogue, err := cm.LoadCatalogue(ctx)
			require.Error(t, err, "a tampered chain must not load")
			assert.Nil(t, catalogue, "a tampered chain must not look like an empty catalogue")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}

			require.Error(t, cm.VerifyIntegrity(ctx))

			_, err = cm.StoreCatalogue(ctx, map[string]*usm.VaultEntry{})
			require.Error(t, err, "a tampered chain must not be restarted from scratch")
		})
	}
}

func TestPrepareSigner_AdoptsLegacyUnsignedChain(t *testing.T) {
	ctx := context.Background()
	storagePath := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	for _, version := range []string{"v1", "v2", "v3", "v4"} {
		stored := readStoredConfig(t, catalogueVersionPath(storagePath, version))
		require.NoError(t, viracochan.VerifyConfigSignature(stored, signer.PublicKey()), version)
		assert.Empty(t, stored.Meta.CSAlg, "adoption must not rewrite the checksum of existing versions")
	}

	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)
	require.NoError(t, cm.VerifyIntegrity(ctx))

	catalogue, err := cm.LoadCatalogue(ctx)
	require.NoError(t, err)
	assert.Len(t, catalogue, 2)

	// New versions switch to SHA-512 and keep linking to the SHA-256 history
	meta, err := cm.StoreCatalogue(ctx, catalogue)
	require.NoError(t, err)
	assert.Equal(t, uint64(5), meta.Version)
	assert.Equal(t, viracochan.ChecksumSHA512, meta.CSAlg)
	require.NoError(t, cm.VerifyIntegrity(ctx))
}

func TestPrepareSigner_AdoptsChainOfExistingIdentity(t *testing.T) {
	ctx := context.Background()
	storagePath := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

	// An install that already paired with peers: the identity exists, the chain is still unsigned
	_, err := identity.LoadOrCreate(keyPath)
	require.NoError(t, err)

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)
	require.NoError(t, cm.VerifyIntegrity(ctx))
}

func TestPrepareSigner_RepeatsInterruptedAdoption(t *testing.T) {
	ctx := context.Background()
	storagePath := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)
	markerPath := filepath.Join(filepath.Dir(keyPath), adoptionMarkerFileName)

	_, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	// The chain was signed, but the process stopped before the adoption was recorded
	require.NoError(t, os.Remove(markerPath))

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	_, err = os.Stat(markerPath)
	require.NoError(t, err)

	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)
	require.NoError(t, cm.VerifyIntegrity(ctx))
}

func TestPrepareSigner_DoesNotAdoptOnceKeysExist(t *testing.T) {
	ctx := context.Background()
	storagePath := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

	_, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	// An unsigned chain appears after the keys were created: it must stay untrusted
	fixture := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	require.NoError(t, os.CopyFS(storagePath, os.DirFS(fixture)))

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	stored := readStoredConfig(t, catalogueVersionPath(storagePath, "v4"))
	assert.False(t, stored.Meta.Signed(), "an unsigned chain must never be signed after first use")

	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)

	_, err = cm.LoadCatalogue(ctx)
	require.ErrorIs(t, err, viracochan.ErrSignatureRequired)
}

func TestPrepareSigner_FailsClosedWhenIdentityIsLost(t *testing.T) {
	ctx := context.Background()

	tests := map[string]struct {
		removeMarker bool
	}{
		"identity lost":            {removeMarker: false},
		"identity and marker lost": {removeMarker: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			storagePath := t.TempDir()
			keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

			signer, err := PrepareSigner(ctx, keyPath, storagePath)
			require.NoError(t, err)
			cm, err := NewCatalogueManager(storagePath, signer)
			require.NoError(t, err)
			_, err = cm.StoreCatalogue(ctx, map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 1}})
			require.NoError(t, err)

			require.NoError(t, os.Remove(keyPath))
			if tt.removeMarker {
				require.NoError(t, os.Remove(filepath.Join(filepath.Dir(keyPath), adoptionMarkerFileName)))
			}

			// A new identity must not take over a chain signed by another one
			newSigner, err := PrepareSigner(ctx, keyPath, storagePath)
			if tt.removeMarker {
				require.Error(t, err, "adoption must refuse a chain signed by other keys")
			} else {
				require.NoError(t, err)
				assert.NotEqual(t, signer.PublicKey(), newSigner.PublicKey())

				cm, err = NewCatalogueManager(storagePath, newSigner)
				require.NoError(t, err)
				_, err = cm.LoadCatalogue(ctx)
				require.Error(t, err, "a chain signed by a lost identity must not load")
				require.Error(t, cm.VerifyIntegrity(ctx))
			}

			stored := readStoredConfig(t, catalogueVersionPath(storagePath, "v1"))
			require.NoError(t, viracochan.VerifyConfigSignature(stored, signer.PublicKey()), "the chain must be left untouched")
			assert.Len(t, stored.Meta.Signatures, 2, "no signatures may be added by the new identity")
		})
	}
}

func TestManager_FailsClosedOnTamperedAppState(t *testing.T) {
	ctx := context.Background()
	storagePath := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)
	manager, err := NewManager(storagePath, signer)
	require.NoError(t, err)

	state, err := manager.LoadAppState(ctx)
	require.NoError(t, err, "a missing config falls back to defaults")
	require.NoError(t, manager.StoreAppState(ctx, state))

	tamperStoredVersion(t, storagePath, "app-state", 1, func(_ *testing.T, cfg *viracochan.Config) {
		cfg.Meta.Signatures = nil
	})

	signer, err = PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)
	manager, err = NewManager(storagePath, signer)
	require.NoError(t, err)

	_, err = manager.LoadAppState(ctx)
	require.ErrorIs(t, err, viracochan.ErrSignatureRequired)

	require.Error(t, manager.StoreAppState(ctx, state), "a tampered config must not be overwritten")
}

// rootedStorageMock is a storage mock rooted at a test directory.
type rootedStorageMock struct {
	*usm.StorageMock
	root string
}

// Root implements usm.Storage.
func (s *rootedStorageMock) Root() string {
	return s.root
}

// PeerKeyPath implements usm.Storage.
func (s *rootedStorageMock) PeerKeyPath() string {
	return PeerKeyPath(s.root)
}

func TestOpenCatalogueManager_SignsMigratedCatalogue(t *testing.T) {
	ctx := context.Background()
	storage := &rootedStorageMock{StorageMock: &usm.StorageMock{}, root: t.TempDir()}
	appState := &usm.AppState{
		VaultCatalogue: map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 3}},
	}

	cm, err := OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err)

	_, err = os.Stat(storage.PeerKeyPath())
	require.NoError(t, err, "the device identity lives in the storage root, outside the chain directory")
	_, err = os.Stat(filepath.Join(storage.Root(), "config.key"))
	assert.True(t, os.IsNotExist(err), "no separate signing key file may be created")

	catalogue, err := cm.LoadCatalogue(ctx)
	require.NoError(t, err)
	require.Contains(t, catalogue, "personal")
	assert.Equal(t, 3, catalogue["personal"].Version)

	stored := readStoredConfig(t, catalogueVersionPath(ConfigDir(storage.Root()), "v1"))
	assert.Len(t, stored.Meta.Signatures, 2)

	// Opening again keeps the same keys and accepts the chain they signed
	_, err = OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err)
}

func TestOpenCatalogueManager_FailsClosedOnTamperedChain(t *testing.T) {
	ctx := context.Background()
	storage := &rootedStorageMock{StorageMock: &usm.StorageMock{}, root: t.TempDir()}
	appState := &usm.AppState{
		VaultCatalogue: map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 3}},
	}

	_, err := OpenCatalogueManager(ctx, storage, appState)
	require.NoError(t, err)

	tamperStoredVersion(t, ConfigDir(storage.Root()), catalogueConfigID, 1, func(_ *testing.T, cfg *viracochan.Config) {
		cfg.Meta.Signatures = nil
	})

	cm, err := OpenCatalogueManager(ctx, storage, appState)
	require.ErrorIs(t, err, viracochan.ErrSignatureRequired)
	assert.Nil(t, cm)
}

func TestOpenCatalogueManager_RequiresAppState(t *testing.T) {
	storage := &rootedStorageMock{StorageMock: &usm.StorageMock{}, root: t.TempDir()}

	_, err := OpenCatalogueManager(context.Background(), storage, nil)
	require.Error(t, err)
}

// breakLegacyChain removes a version from the middle of the unsigned fixture chain.
func breakLegacyChain(t *testing.T, storagePath string) {
	t.Helper()
	require.NoError(t, os.Remove(catalogueVersionPath(storagePath, "v2")))
}

func TestPrepareSigner_SetsAsideBrokenUnsignedChain(t *testing.T) {
	ctx := context.Background()
	storagePath := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)
	breakLegacyChain(t, storagePath)

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err, "a broken chain that was never signed must not block the upgrade")

	setAside, err := filepath.Glob(storagePath + unverifiedSuffix + "*")
	require.NoError(t, err)
	require.Len(t, setAside, 1, "the broken chain must be kept aside, not deleted")
	_, err = os.Stat(filepath.Join(setAside[0], "journal.jsonl"))
	require.NoError(t, err)

	// A fresh, signed chain is created in its place
	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)
	require.NoError(t, cm.MigrateFromLegacy(ctx, map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: 2}}))
	require.NoError(t, cm.VerifyIntegrity(ctx))
	assert.Equal(t, uint64(1), cm.GetChainVersion(ctx))

	// The next start accepts it and sets nothing else aside
	_, err = PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)
	setAside, err = filepath.Glob(storagePath + unverifiedSuffix + "*")
	require.NoError(t, err)
	assert.Len(t, setAside, 1)
}

func TestPrepareSigner_NeverSetsAsideAfterAdoption(t *testing.T) {
	ctx := context.Background()
	storagePath := copyFixtureTree(t, filepath.Join("testdata", legacyCatalogueFixture))
	keyPath := filepath.Join(t.TempDir(), usm.PeerKeyFileName)

	_, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)

	// Damage after adoption is tampering or corruption of a trusted chain: it must fail closed
	breakLegacyChain(t, storagePath)
	tamperStoredVersion(t, storagePath, catalogueConfigID, 4, func(_ *testing.T, cfg *viracochan.Config) {
		cfg.Meta.Signatures = nil
	})

	signer, err := PrepareSigner(ctx, keyPath, storagePath)
	require.NoError(t, err)
	cm, err := NewCatalogueManager(storagePath, signer)
	require.NoError(t, err)
	require.Error(t, cm.VerifyIntegrity(ctx))

	setAside, err := filepath.Glob(storagePath + unverifiedSuffix + "*")
	require.NoError(t, err)
	assert.Empty(t, setAside, "a chain that was already adopted must never be set aside")
}

func TestPrepareSigner_NeverSetsAsideForeignSignedChain(t *testing.T) {
	ctx := context.Background()
	storagePath := t.TempDir()

	// A chain signed by another identity, then broken, with no adoption marker for this identity
	otherSigner := prepareTestSigner(t, storagePath)
	cm, err := NewCatalogueManager(storagePath, otherSigner)
	require.NoError(t, err)
	for version := 1; version <= 3; version++ {
		_, err = cm.StoreCatalogue(ctx, map[string]*usm.VaultEntry{"personal": {Name: "personal", Version: version}})
		require.NoError(t, err)
	}
	require.NoError(t, os.Remove(catalogueVersionPath(storagePath, "v2")))

	_, err = PrepareSigner(ctx, filepath.Join(t.TempDir(), usm.PeerKeyFileName), storagePath)
	require.Error(t, err, "data signed by other keys must never be discarded or adopted")

	setAside, err := filepath.Glob(storagePath + unverifiedSuffix + "*")
	require.NoError(t, err)
	assert.Empty(t, setAside)
	_, err = os.Stat(catalogueVersionPath(storagePath, "v3"))
	require.NoError(t, err, "the chain must be left in place")
}
