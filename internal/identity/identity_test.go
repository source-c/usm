package identity

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadOrCreate_CreatesNewKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "nested", "peer.key")

	priv, err := LoadOrCreate(keyPath)
	require.NoError(t, err)
	assert.NotNil(t, priv)

	_, err = os.Stat(keyPath)
	require.NoError(t, err)

	entries, err := os.ReadDir(filepath.Dir(keyPath))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary files must be left behind")
}

func TestLoadOrCreate_LoadsExistingKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "peer.key")

	priv1, err := LoadOrCreate(keyPath)
	require.NoError(t, err)

	priv2, err := LoadOrCreate(keyPath)
	require.NoError(t, err)

	raw1, err := priv1.Raw()
	require.NoError(t, err)
	raw2, err := priv2.Raw()
	require.NoError(t, err)
	assert.Equal(t, raw1, raw2)
}

func TestLoadOrCreate_FilePermissions(t *testing.T) {
	if runtime.GOOS == windowsOS {
		t.Skip("POSIX permission bits do not apply")
	}

	keyPath := filepath.Join(t.TempDir(), "peer.key")

	_, err := LoadOrCreate(keyPath)
	require.NoError(t, err)

	info, err := os.Stat(keyPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(keyFileMode), info.Mode().Perm())

	// Permissions widened afterwards are tightened again on load
	require.NoError(t, os.Chmod(keyPath, 0o644)) //nolint:gosec // deliberately too permissive

	_, err = LoadOrCreate(keyPath)
	require.NoError(t, err)

	info, err = os.Stat(keyPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(keyFileMode), info.Mode().Perm())
}

func TestLoadOrCreate_NeverReplacesAnUnreadableKey(t *testing.T) {
	tests := map[string]string{
		"not base64":      "not base64 !!!",
		"not a key":       "aGVsbG8gd29ybGQ=",
		"empty":           "",
		"truncated write": "CAESQ",
	}

	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			keyPath := filepath.Join(t.TempDir(), "peer.key")
			require.NoError(t, os.WriteFile(keyPath, []byte(content), keyFileMode))

			_, err := LoadOrCreate(keyPath)
			require.Error(t, err)

			data, err := os.ReadFile(keyPath) //nolint:gosec // test path
			require.NoError(t, err)
			assert.Equal(t, content, string(data), "a damaged key file must be left untouched")
		})
	}
}

func TestLoadOrCreate_PathIsADirectory(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "peer.key")
	require.NoError(t, os.Mkdir(keyPath, 0o700))

	_, err := LoadOrCreate(keyPath)
	require.Error(t, err)
}

func TestLoadOrCreate_AcceptsTrailingNewline(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "peer.key")

	priv1, err := LoadOrCreate(keyPath)
	require.NoError(t, err)

	data, err := os.ReadFile(keyPath) //nolint:gosec // test path
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(keyPath, append(data, '\n'), keyFileMode))

	priv2, err := LoadOrCreate(keyPath)
	require.NoError(t, err)
	assert.True(t, priv1.Equals(priv2))
}
