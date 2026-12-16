package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"apps.z7.ai/usm/internal/usm"
	"github.com/source-c/viracochan"
)

const catalogueConfigID = "vault-catalogue"

// CatalogueManager wraps Viracochan for versioned, integrity-checked vault catalogue storage.
// Each mutation creates a new immutable chain entry with a checksum, so sync negotiation can use the
// checksum to prove two peers have identical catalogue state. Every entry is signed with the device's
// hybrid (Schnorr + ML-DSA-65) key, and entries not signed by it are rejected on read.
type CatalogueManager struct {
	vcManager *viracochan.Manager
}

// NewCatalogueManager creates a CatalogueManager backed by the given storage root.
// The Viracochan files live under <storagePath>/ alongside the preferences chain.
// See PrepareSigner for how the signer is obtained.
func NewCatalogueManager(storagePath string, signer *viracochan.Signer) (*CatalogueManager, error) {
	vcManager, err := newSecuredVCManager(storagePath, signer)
	if err != nil {
		return nil, err
	}

	return &CatalogueManager{vcManager: vcManager}, nil
}

// LoadCatalogue returns the current vault catalogue from the Viracochan chain.
// Returns an empty map (not nil) if no chain exists yet.
func (cm *CatalogueManager) LoadCatalogue(ctx context.Context) (map[string]*usm.VaultEntry, error) {
	cfg, err := cm.vcManager.GetLatest(ctx, catalogueConfigID)
	if err != nil {
		// ATTN: only a missing chain yields an empty catalogue. A chain that fails its integrity or
		// signature checks must not look like "no vaults" to sync negotiation.
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to load catalogue: %w", err)
		}
		return make(map[string]*usm.VaultEntry), nil
	}

	var catalogue map[string]*usm.VaultEntry
	if err := json.Unmarshal(cfg.Content, &catalogue); err != nil {
		return nil, fmt.Errorf("failed to unmarshal catalogue: %w", err)
	}
	if catalogue == nil {
		catalogue = make(map[string]*usm.VaultEntry)
	}
	return catalogue, nil
}

// StoreCatalogue persists the entire vault catalogue as a new chain version.
// Returns the chain metadata (version, checksum) for stamping entries.
func (cm *CatalogueManager) StoreCatalogue(ctx context.Context, catalogue map[string]*usm.VaultEntry) (*viracochan.Meta, error) {
	content, err := json.Marshal(catalogue)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal catalogue: %w", err)
	}

	exists, err := cm.configExists(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to check config existence: %w", err)
	}

	var cfg *viracochan.Config
	if !exists {
		cfg, err = cm.vcManager.Create(ctx, catalogueConfigID, json.RawMessage(content))
	} else {
		cfg, err = cm.vcManager.Update(ctx, catalogueConfigID, json.RawMessage(content))
	}
	if err != nil {
		return nil, fmt.Errorf("failed to store catalogue: %w", err)
	}

	meta := cfg.Meta
	return &meta, nil
}

// UpdateVaultEntry loads the catalogue, applies the existing UpdateVaultCatalogue logic,
// stores the result through Viracochan, and stamps the entry with chain metadata.
func (cm *CatalogueManager) UpdateVaultEntry(ctx context.Context, vault *usm.Vault, storage usm.Storage) (*viracochan.Meta, error) {
	catalogue, err := cm.LoadCatalogue(ctx)
	if err != nil {
		return nil, err
	}

	usm.UpdateVaultCatalogue(catalogue, vault, storage)

	meta, err := cm.StoreCatalogue(ctx, catalogue)
	if err != nil {
		return nil, err
	}

	// Stamp the updated entry with the chain checksum
	// ATTN: VaultEntry.Version tracks per-vault modifications and is managed by
	// usm.UpdateVaultCatalogue — do NOT overwrite it with the chain version.
	if entry, ok := catalogue[vault.Name]; ok {
		entry.ChainCS = meta.CS
		meta, err = cm.StoreCatalogue(ctx, catalogue)
		if err != nil {
			return nil, err
		}
	}

	return meta, nil
}

// GetChainVersion returns the current chain version, or 0 if no chain exists or it cannot be trusted.
func (cm *CatalogueManager) GetChainVersion(ctx context.Context) uint64 {
	cfg, err := cm.vcManager.GetLatest(ctx, catalogueConfigID)
	if err != nil {
		return 0
	}
	return cfg.Meta.Version
}

// MigrateFromLegacy imports an existing catalogue from the legacy usm.json path
// into the Viracochan chain. Idempotent — does nothing if the chain already exists.
func (cm *CatalogueManager) MigrateFromLegacy(ctx context.Context, catalogue map[string]*usm.VaultEntry) error {
	exists, err := cm.configExists(ctx)
	if err != nil {
		return fmt.Errorf("failed to check config existence: %w", err)
	}
	if exists {
		return nil
	}
	if len(catalogue) == 0 {
		return nil
	}

	_, err = cm.vcManager.Create(ctx, catalogueConfigID, catalogue)
	if err != nil {
		return fmt.Errorf("failed to create catalogue chain: %w", err)
	}
	return nil
}

// configExists checks whether the vault-catalogue chain has been created.
func (cm *CatalogueManager) configExists(ctx context.Context) (bool, error) {
	_, err := cm.vcManager.GetLatest(ctx, catalogueConfigID)
	if err == nil {
		return true, nil
	}
	// ATTN: only a missing chain means "not created". Integrity and signature failures are reported,
	// so that a damaged or tampered chain is never restarted from scratch.
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// VerifyIntegrity validates the whole catalogue chain: checksums, links between versions, journal
// consistency and the signatures of every version. A chain that does not exist yet is valid.
func (cm *CatalogueManager) VerifyIntegrity(ctx context.Context) error {
	exists, err := cm.configExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return cm.vcManager.ValidateChain(ctx, catalogueConfigID)
}

// OnCatalogueUpdate satisfies usm.CatalogueObserver so the manager can be
// wired as a post-mutation hook on OSStorage, keeping the Viracochan chain
// in sync with every local vault change.
func (cm *CatalogueManager) OnCatalogueUpdate(ctx context.Context, vault *usm.Vault, storage usm.Storage) error {
	_, err := cm.UpdateVaultEntry(ctx, vault, storage)
	return err
}

// ConfigDir returns the Viracochan config directory path for the given storage root.
func ConfigDir(storageRoot string) string {
	return filepath.Join(storageRoot, "config")
}

// OpenCatalogueManager opens the signed vault catalogue chain of the given storage: it derives the
// signing keys from the device identity (created on first use), verifies the whole chain, migrates the legacy catalogue
// into it if needed and wires the manager as catalogue observer of the storage.
//
// ATTN: callers must treat an error as "the catalogue cannot be trusted" and keep sync off, rather
// than fall back to the unauthenticated legacy catalogue.
func OpenCatalogueManager(ctx context.Context, s usm.Storage, appState *usm.AppState) (*CatalogueManager, error) {
	if appState == nil {
		return nil, errors.New("app state is required")
	}

	configDir := ConfigDir(s.Root())

	signer, err := PrepareSigner(ctx, s.PeerKeyPath(), configDir)
	if err != nil {
		return nil, fmt.Errorf("could not prepare the config signer: %w", err)
	}

	cm, err := NewCatalogueManager(configDir, signer)
	if err != nil {
		return nil, fmt.Errorf("could not create catalogue manager: %w", err)
	}

	// ATTN: verify the full history once when opening. Later reads only check what the latest state
	// is rebuilt from, so this is where a tampered or foreign-signed earlier version is caught.
	if err := cm.VerifyIntegrity(ctx); err != nil {
		return nil, fmt.Errorf("catalogue chain failed verification: %w", err)
	}

	if err := cm.MigrateFromLegacy(ctx, appState.VaultCatalogue); err != nil {
		return nil, fmt.Errorf("could not migrate catalogue to Viracochan: %w", err)
	}

	// ATTN: wire the manager as a catalogue observer so that every local vault mutation (add/edit/delete
	// item, password change) updates the chain. Without this, sync negotiation uses stale metadata.
	if osStorage, ok := s.(*usm.OSStorage); ok {
		osStorage.SetCatalogueObserver(cm)
	}

	return cm, nil
}
