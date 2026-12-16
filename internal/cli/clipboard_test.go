//go:build darwin || linux || windows

package cli

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.design/x/clipboard"
)

// clipboardTestEnv enables the test that writes to the real system clipboard.
const clipboardTestEnv = "USM_TEST_CLIPBOARD"

func TestSensitiveMarkers(t *testing.T) {
	tests := map[string]map[string][]byte{
		"darwin": {
			"org.nspasteboard.ConcealedType": []byte("secret"),
		},
		"linux": {
			"x-kde-passwordManagerHint": []byte("secret"),
		},
		"windows": {
			"ExcludeClipboardContentFromMonitorProcessing": {0, 0, 0, 0},
			"CanIncludeInClipboardHistory":                 {0, 0, 0, 0},
			"CanUploadToCloudClipboard":                    {0, 0, 0, 0},
		},
	}

	for goos, want := range tests {
		t.Run(goos, func(t *testing.T) {
			got := map[string][]byte{}
			for _, marker := range sensitiveMarkers(goos) {
				require.NotEmpty(t, marker.value, "a marker without a value may not be published")
				got[marker.name] = marker.value
			}
			assert.Equal(t, want, got)
		})
	}

	assert.Empty(t, sensitiveMarkers("plan9"))
}

// TestWriteToClipboard_MarksContentSensitive writes to the real system clipboard and therefore
// replaces whatever is on it. It only runs when USM_TEST_CLIPBOARD is set.
func TestWriteToClipboard_MarksContentSensitive(t *testing.T) {
	if os.Getenv(clipboardTestEnv) == "" {
		t.Skipf("set %s=1 to run: this test overwrites the system clipboard", clipboardTestEnv)
	}
	if err := initClipboard(); err != nil {
		t.Skipf("no clipboard available: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	secret := []byte("usm-clipboard-test")
	require.NoError(t, writeToClipboard(ctx, secret))

	current, err := clipboard.Read(ctx, clipboard.FmtText)
	require.NoError(t, err)
	assert.Equal(t, secret, current)

	sensitive, err := clipboard.Sensitive(ctx)
	require.NoError(t, err)
	assert.True(t, sensitive, "copied secrets must carry the sensitive marker")

	// Leave nothing secret-looking behind
	_, err = clipboard.Write(ctx, clipboard.FmtText, []byte(""))
	require.NoError(t, err)
}
