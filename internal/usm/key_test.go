package usm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	hybridRecipientPrefix = "age1pq1"
	legacyIdentityPrefix  = "AGE-SECRET-KEY-1"
)

// writeLegacyKeyFile writes a key file the way versions before post-quantum keys did:
// an X25519 identity protected by the password.
func writeLegacyKeyFile(t *testing.T, password string, w io.Writer) *age.X25519Identity {
	t.Helper()

	identity, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	recipient, err := age.NewScryptRecipient(password)
	require.NoError(t, err)
	// keep the test fast: the work factor is not what is being tested
	recipient.SetWorkFactor(10)

	a := armor.NewWriter(w)
	e, err := age.Encrypt(a, recipient)
	require.NoError(t, err)

	_, err = fmt.Fprintf(e, "# created: %s\n# public key: %s\n%s\n", time.Now().UTC().Format(time.RFC3339), identity.Recipient(), identity)
	require.NoError(t, err)
	require.NoError(t, e.Close())
	require.NoError(t, a.Close())

	return identity
}

// newLegacyVault creates a vault holding one note, encrypted with an X25519 key like earlier versions did.
func newLegacyVault(t *testing.T, storage Storage, name, password string) (*Vault, *Note) {
	t.Helper()

	require.NoError(t, os.MkdirAll(vaultRootPath(storage, name), 0o700))
	keyFile, err := os.OpenFile(keyPath(storage, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // test path
	require.NoError(t, err)
	writeLegacyKeyFile(t, password, keyFile)
	require.NoError(t, keyFile.Close())

	key, err := storage.LoadVaultKey(name, password)
	require.NoError(t, err)
	require.False(t, key.PostQuantum())

	vault, err := storage.CreateVault(name, key)
	require.NoError(t, err)

	note := NewNote()
	note.Name = "note"
	note.Value = "secret"
	require.NoError(t, vault.AddItem(note))
	require.NoError(t, storage.StoreItem(vault, note))
	require.NoError(t, storage.StoreVault(vault))

	return vault, note
}

// roundTrip encrypts a message with the key and decrypts it again.
func roundTrip(t *testing.T, key *Key, message string) (ciphertext []byte, plaintext string) {
	t.Helper()

	buf := &bytes.Buffer{}
	w, err := key.Encrypt(buf)
	require.NoError(t, err)
	_, err = io.WriteString(w, message)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	ciphertext = bytes.Clone(buf.Bytes())

	r, err := key.Decrypt(buf)
	require.NoError(t, err)
	decrypted, err := io.ReadAll(r)
	require.NoError(t, err)

	return ciphertext, string(decrypted)
}

func TestMakeKey_CreatesPostQuantumKey(t *testing.T) {
	password := "secret"
	keyFile := &bytes.Buffer{}

	key, err := MakeKey(password, keyFile)
	require.NoError(t, err)

	assert.True(t, key.PostQuantum())
	assert.True(t, strings.HasPrefix(key.String(), hybridIdentityPrefix))
	assert.True(t, strings.HasPrefix(key.publicKey(), hybridRecipientPrefix))
	assert.NotContains(t, keyFile.String(), "AGE-SECRET-KEY", "the key file must not expose the identity")

	ciphertext, plaintext := roundTrip(t, key, "hello")
	assert.Equal(t, "hello", plaintext)
	assert.Contains(t, string(ciphertext), "mlkem768x25519", "data must be encrypted to the hybrid recipient")
	assert.NotContains(t, string(ciphertext), "-> X25519", "data must not be encrypted to an X25519-only recipient")

	loaded, err := LoadKey(password, keyFile)
	require.NoError(t, err)
	assert.True(t, loaded.PostQuantum())
	assert.Equal(t, key.String(), loaded.String())
	assert.Equal(t, key.Fingerprint(), loaded.Fingerprint())

	r, err := loaded.Decrypt(bytes.NewReader(ciphertext))
	require.NoError(t, err)
	decrypted, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(decrypted))
}

func TestMakeOneTimeKey_IsPostQuantum(t *testing.T) {
	key, err := MakeOneTimeKey()
	require.NoError(t, err)
	assert.True(t, key.PostQuantum())
}

func TestLoadKey_LegacyX25519KeyStillWorks(t *testing.T) {
	password := "secret"
	keyFile := &bytes.Buffer{}
	identity := writeLegacyKeyFile(t, password, keyFile)

	// Data written by an earlier version
	legacyCiphertext := &bytes.Buffer{}
	w, err := age.Encrypt(legacyCiphertext, identity.Recipient())
	require.NoError(t, err)
	_, err = io.WriteString(w, "old data")
	require.NoError(t, err)
	require.NoError(t, w.Close())

	key, err := LoadKey(password, keyFile)
	require.NoError(t, err)

	assert.False(t, key.PostQuantum())
	assert.Equal(t, identity.String(), key.String())

	// The fingerprint must not change for existing vaults: sync compares it between peers
	assert.Equal(t, (&Key{legacy: identity}).Fingerprint(), key.Fingerprint())

	r, err := key.Decrypt(legacyCiphertext)
	require.NoError(t, err)
	decrypted, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "old data", string(decrypted))

	_, plaintext := roundTrip(t, key, "new data")
	assert.Equal(t, "new data", plaintext)
}

func TestLoadKey_WrongPassword(t *testing.T) {
	keyFile := &bytes.Buffer{}
	_, err := MakeKey("secret", keyFile)
	require.NoError(t, err)

	_, err = LoadKey("wrong", keyFile)
	require.Error(t, err)

	var noMatch *age.NoIdentityMatchError
	assert.ErrorAs(t, err, &noMatch, "the UI relies on this error to report a wrong password")
}

func TestKey_JSONRoundTrip(t *testing.T) {
	hybrid, err := MakeOneTimeKey()
	require.NoError(t, err)

	legacyIdentity, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	legacy := &Key{legacy: legacyIdentity}

	for name, key := range map[string]*Key{"hybrid": hybrid, "legacy": legacy} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(key)
			require.NoError(t, err)

			decoded := &Key{}
			require.NoError(t, json.Unmarshal(data, decoded))

			assert.Equal(t, key.String(), decoded.String())
			assert.Equal(t, key.PostQuantum(), decoded.PostQuantum())
			assert.Equal(t, key.Fingerprint(), decoded.Fingerprint())
		})
	}

	t.Run("invalid", func(t *testing.T) {
		for _, encoded := range []string{`""`, `"not a key"`, `"AGE-SECRET-KEY-PQ-1INVALID"`, `"AGE-SECRET-KEY-1INVALID"`} {
			require.Error(t, json.Unmarshal([]byte(encoded), &Key{}), encoded)
		}
	})
}

func TestKey_SecretWorksForBothKeyTypes(t *testing.T) {
	hybrid, err := MakeOneTimeKey()
	require.NoError(t, err)

	legacyIdentity, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	legacy := &Key{legacy: legacyIdentity}

	for name, key := range map[string]*Key{"hybrid": hybrid, "legacy": legacy} {
		t.Run(name, func(t *testing.T) {
			password := NewPassword()
			password.Mode = CustomPassword
			password.Format = UppercaseFormat | LowercaseFormat | DigitsFormat
			password.Length = 24

			secret, err := key.Secret(password)
			require.NoError(t, err)
			assert.Len(t, secret, 24)
		})
	}
}

func TestUpgradeVaultKey_ReencryptsLegacyVault(t *testing.T) {
	name := "legacy"
	password := "secret"

	storage, err := NewOSStorageRooted(t.TempDir())
	require.NoError(t, err)

	vault, note := newLegacyVault(t, storage, name, password)
	legacyFingerprint := vault.Key().Fingerprint()
	legacyKey := vault.Key()

	upgraded, err := storage.UpgradeVaultKey(vault, password)
	require.NoError(t, err)
	require.NotNil(t, upgraded)

	assert.True(t, upgraded.Key().PostQuantum())
	assert.NotEqual(t, legacyFingerprint, upgraded.Key().Fingerprint())
	assert.Equal(t, vault.Size(), upgraded.Size())
	assert.Equal(t, vault.Created, upgraded.Created)

	// The same password opens the upgraded vault, now with a post-quantum key
	key, err := storage.LoadVaultKey(name, password)
	require.NoError(t, err)
	require.True(t, key.PostQuantum())

	reloaded, err := storage.LoadVault(name, key)
	require.NoError(t, err)
	meta := reloaded.ItemMetadata[note.Type][note.ID()]
	require.NotNil(t, meta)
	item, err := storage.LoadItem(reloaded, meta)
	require.NoError(t, err)
	assert.Equal(t, note.Value, item.(*Note).Value)

	// Nothing in the active vault is still encrypted to the old X25519 key
	entries, err := os.ReadDir(vaultRootPath(storage, name))
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		if entry.Name() == keyFileName {
			continue
		}
		data, err := os.ReadFile(vaultRootPath(storage, name) + string(os.PathSeparator) + entry.Name()) //nolint:gosec // test path
		require.NoError(t, err)
		assert.Contains(t, string(data), "mlkem768x25519", entry.Name())
		_, err = legacyKey.Decrypt(bytes.NewReader(data))
		require.Error(t, err, "%s must not be readable with the old key", entry.Name())
	}

	// No copy encrypted with the old key is left behind
	siblings, err := os.ReadDir(filepath.Dir(vaultRootPath(storage, name)))
	require.NoError(t, err)
	require.Len(t, siblings, 1, "only the upgraded vault may remain")
	assert.Equal(t, name, siblings[0].Name())
}

func TestUpgradeVaultKey_LeavesPostQuantumVaultUntouched(t *testing.T) {
	name := "modern"
	password := "secret"

	storage, err := NewOSStorageRooted(t.TempDir())
	require.NoError(t, err)

	key, err := storage.CreateVaultKey(name, password)
	require.NoError(t, err)
	require.True(t, key.PostQuantum())
	vault, err := storage.CreateVault(name, key)
	require.NoError(t, err)

	keyFileBefore, err := os.ReadFile(keyPath(storage, name)) //nolint:gosec // test path
	require.NoError(t, err)

	upgraded, err := storage.UpgradeVaultKey(vault, password)
	require.NoError(t, err)
	assert.Same(t, vault, upgraded)

	keyFileAfter, err := os.ReadFile(keyPath(storage, name)) //nolint:gosec // test path
	require.NoError(t, err)
	assert.Equal(t, keyFileBefore, keyFileAfter)
}

func TestUpgradeVaultKey_WrongPasswordChangesNothing(t *testing.T) {
	name := "legacy"
	password := "secret"

	storage, err := NewOSStorageRooted(t.TempDir())
	require.NoError(t, err)

	vault, note := newLegacyVault(t, storage, name, password)

	_, err = storage.UpgradeVaultKey(vault, "wrong")
	require.Error(t, err)

	_, err = storage.UpgradeVaultKey(nil, password)
	require.Error(t, err)

	key, err := storage.LoadVaultKey(name, password)
	require.NoError(t, err)
	assert.False(t, key.PostQuantum(), "a failed upgrade must leave the vault as it was")

	reloaded, err := storage.LoadVault(name, key)
	require.NoError(t, err)
	item, err := storage.LoadItem(reloaded, reloaded.ItemMetadata[note.Type][note.ID()])
	require.NoError(t, err)
	assert.Equal(t, note.Value, item.(*Note).Value)
}

func TestChangeVaultPassword_UpgradesLegacyVault(t *testing.T) {
	name := "legacy"

	storage, err := NewOSStorageRooted(t.TempDir())
	require.NoError(t, err)

	vault, _ := newLegacyVault(t, storage, name, "old-secret")

	newVault, err := storage.ChangeVaultPassword(vault, "old-secret", "new-secret")
	require.NoError(t, err)
	assert.True(t, newVault.Key().PostQuantum(), "changing the password must also move the vault to a post-quantum key")

	// A password change keeps the previous generation as a backup
	siblings, err := os.ReadDir(filepath.Dir(vaultRootPath(storage, name)))
	require.NoError(t, err)
	assert.Len(t, siblings, 2)
}

func TestUpgradeVaultKey_RemovesPreviousBackupGeneration(t *testing.T) {
	name := "legacy"

	storage, err := NewOSStorageRooted(t.TempDir())
	require.NoError(t, err)

	vault, _ := newLegacyVault(t, storage, name, "secret")

	// The backup of the generation right before this one is encrypted with a pre-quantum key as well
	earlierBackup := fmt.Sprintf("%s.v%d", vaultRootPath(storage, name), catalogueVaultVersion(storage, name)-1)
	require.NoError(t, os.MkdirAll(earlierBackup, 0o700))

	_, err = storage.UpgradeVaultKey(vault, "secret")
	require.NoError(t, err)

	siblings, err := os.ReadDir(filepath.Dir(vaultRootPath(storage, name)))
	require.NoError(t, err)
	require.Len(t, siblings, 1, "no backup generation may remain")
	assert.Equal(t, name, siblings[0].Name())
}
