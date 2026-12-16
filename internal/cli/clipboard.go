//go:build darwin || linux || windows

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"

	"golang.design/x/clipboard"
)

// Platform conventions that mark clipboard content as sensitive. Clipboard managers, clipboard
// histories and tools that sync the clipboard between machines leave content marked this way alone.
const (
	// darwinConcealedType is the nspasteboard.org pasteboard type for secrets. Its presence is what
	// matters; the value is not interpreted
	darwinConcealedType = "org.nspasteboard.ConcealedType"
	concealedValue      = "secret"
	// x11PasswordManagerHint is the X11 and Wayland target set by password managers; its value is "secret"
	x11PasswordManagerHint = "x-kde-passwordManagerHint"
	// windowsExcludeFromMonitoring excludes the content from clipboard monitors by its presence
	windowsExcludeFromMonitoring = "ExcludeClipboardContentFromMonitorProcessing"
	// windowsHistoryOptOut and windowsCloudOptOut keep the content out of the clipboard history and
	// the cloud clipboard when their DWORD value is 0
	windowsHistoryOptOut = "CanIncludeInClipboardHistory"
	windowsCloudOptOut   = "CanUploadToCloudClipboard"
)

// sensitiveMarker is one clipboard format, and its value, marking the clipboard content as sensitive.
type sensitiveMarker struct {
	name  string
	value []byte
}

// sensitiveMarkers returns the markers that tell the given operating system, and the clipboard tools
// running on it, that the copied content is a secret.
func sensitiveMarkers(goos string) []sensitiveMarker {
	switch goos {
	case "darwin":
		return []sensitiveMarker{{name: darwinConcealedType, value: []byte(concealedValue)}}
	case "windows":
		zero := []byte{0, 0, 0, 0}
		return []sensitiveMarker{
			{name: windowsExcludeFromMonitoring, value: zero},
			{name: windowsHistoryOptOut, value: zero},
			{name: windowsCloudOptOut, value: zero},
		}
	case "linux":
		return []sensitiveMarker{{name: x11PasswordManagerHint, value: []byte(concealedValue)}}
	default:
		return nil
	}
}

// initClipboard initializes the clipboard.
// It returns an error if the clipboard is not available to use.
func initClipboard() error {
	return clipboard.Init()
}

// writeToClipboard writes provided data to clipboard, marked as sensitive.
//
// ATTN: the data is a secret, so it is published together with the platform's "sensitive content"
// marker. Without it, clipboard histories and clipboard sync tools would keep or upload a copy.
func writeToClipboard(ctx context.Context, data []byte) error {
	items := []clipboard.Option{clipboard.Item{Format: clipboard.FmtText, Bytes: data}}
	for _, marker := range sensitiveMarkers(runtime.GOOS) {
		items = append(items, clipboard.Item{Format: clipboard.Register(marker.name), Bytes: marker.value})
	}

	if _, err := clipboard.WriteAll(ctx, items...); err != nil {
		return fmt.Errorf("unable to write data to clipboard: %w", err)
	}

	// The data is on the clipboard once the write returns: read it back to make sure it is ours
	current, err := clipboard.Read(ctx, clipboard.FmtText)
	if err != nil {
		if errors.Is(err, clipboard.ErrNoData) {
			return errors.New("clipboard has been overwritten by others and data is lost")
		}
		return fmt.Errorf("unable to verify data written to clipboard: %w", err)
	}
	if !bytes.Equal(current, data) {
		return errors.New("clipboard has been overwritten by others and data is lost")
	}

	return nil
}
