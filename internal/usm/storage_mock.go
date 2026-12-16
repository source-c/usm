package usm

import (
	"errors"
	"os"
	"path/filepath"
)

var (
	_ Storage         = (*StorageMock)(nil)
	_ AppStateStorage = (*AppStateStorageMock)(nil)
	_ ItemStorage     = (*ItemStorageMock)(nil)
	_ VaultStorage    = (*VaultStorageMock)(nil)
)

var ErrCallbackRequired = errors.New("callback required")

type StorageMock struct {
	AppStateStorageMock
	VaultStorageMock
	ItemStorageMock
	OnSocketAgentPath  func() string
	OnMigrateCatalogue func() error
}

// LockFilePath implements Storage.
func (*StorageMock) LockFilePath() string {
	return filepath.Join(os.TempDir(), "usm_lock_file_mock")
}

// LogFilePath implements Storage.
func (*StorageMock) LogFilePath() string {
	return filepath.Join(os.TempDir(), "usm_log_file_mock")
}

// PeerKeyPath implements Storage.
func (c *StorageMock) PeerKeyPath() string {
	return filepath.Join(os.TempDir(), "usm_peer_key_mock")
}

// TrustedPeersPath implements Storage.
func (c *StorageMock) TrustedPeersPath() string {
	return filepath.Join(os.TempDir(), "usm_trusted_peers_mock")
}

// Root implements Storage.
func (c *StorageMock) Root() string {
	return filepath.Join(os.TempDir(), "usm_root_mock")
}

// SocketAgentPath implements Storage.
func (c *StorageMock) SocketAgentPath() string {
	return filepath.Join(os.TempDir(), "usm_socket_agent_path_mock")
}

// MigrateVaultCatalogue implements Storage.
func (c *StorageMock) MigrateVaultCatalogue() error {
	if c.OnMigrateCatalogue == nil {
		return nil
	}
	return c.OnMigrateCatalogue()
}

type AppStateStorageMock struct {
	OnLoadAppState  func() (*AppState, error)
	OnStoreAppState func(s *AppState) error
}

// LoadAppState implements AppStateStorage.
func (c *AppStateStorageMock) LoadAppState() (*AppState, error) {
	if c.OnLoadAppState == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnLoadAppState()
}

// StoreAppState implements AppStateStorage.
func (c *AppStateStorageMock) StoreAppState(s *AppState) error {
	if c.OnStoreAppState == nil {
		return ErrCallbackRequired
	}
	return c.OnStoreAppState(s)
}

type VaultStorageMock struct {
	// CreateVault encrypts and stores an empty vault into the underlying storage.
	OnCreateVault func(name string, key *Key) (*Vault, error)
	// LoadVaultKey creates and stores a Key used to encrypt and decrypt the vault data
	// The file containing the key is encrypted using the provided password
	OnCreateVaultKey func(name string, password string) (*Key, error)
	// DeleteVault delete the specified vault
	OnDeleteVault func(name string) error
	// LoadVault returns a vault decrypting from the underlying storage
	OnLoadVault func(name string, key *Key) (*Vault, error)
	// LoadVaultKey returns the Key used to encrypt and decrypt the vault data
	OnLoadVaultKey func(name string, password string) (*Key, error)
	// StoreVault encrypts and stores the vault into the underlying storage
	OnStoreVault func(vault *Vault) error
	// Vaults returns the list of vault names from the storage
	OnVaults func() ([]string, error)
	// ChangeVaultPassword re-encrypts the vault data using a newly generated key
	OnChangeVaultPassword func(vault *Vault, oldPassword string, newPassword string) (*Vault, error)
	// UpgradeVaultKey re-encrypts the vault data using a newly generated post-quantum key
	OnUpgradeVaultKey func(vault *Vault, password string) (*Vault, error)
}

// CreateVault implements VaultStorage.
func (c *VaultStorageMock) CreateVault(name string, key *Key) (*Vault, error) {
	if c.OnCreateVault == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnCreateVault(name, key)
}

// CreateVaultKey implements VaultStorage.
func (c *VaultStorageMock) CreateVaultKey(name string, password string) (*Key, error) {
	if c.OnCreateVaultKey == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnCreateVaultKey(name, password)
}

// DeleteVault implements VaultStorage.
func (c *VaultStorageMock) DeleteVault(name string) error {
	if c.OnDeleteVault == nil {
		return nil
	}
	return c.OnDeleteVault(name)
}

// LoadVault implements VaultStorage.
func (c *VaultStorageMock) LoadVault(name string, key *Key) (*Vault, error) {
	if c.OnLoadVault == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnLoadVault(name, key)
}

// LoadVaultKey implements VaultStorage.
func (c *VaultStorageMock) LoadVaultKey(name string, password string) (*Key, error) {
	if c.OnLoadVaultKey == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnLoadVaultKey(name, password)
}

// StoreVault implements VaultStorage.
func (c *VaultStorageMock) StoreVault(vault *Vault) error {
	if c.OnStoreVault == nil {
		return ErrCallbackRequired
	}
	return c.OnStoreVault(vault)
}

// Vaults implements VaultStorage.
func (c *VaultStorageMock) Vaults() ([]string, error) {
	if c.OnVaults == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnVaults()
}

// ChangeVaultPassword implements VaultStorage.
func (c *VaultStorageMock) ChangeVaultPassword(vault *Vault, oldPassword string, newPassword string) (*Vault, error) {
	if c.OnChangeVaultPassword == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnChangeVaultPassword(vault, oldPassword, newPassword)
}

// UpgradeVaultKey implements VaultStorage.
func (c *VaultStorageMock) UpgradeVaultKey(vault *Vault, password string) (*Vault, error) {
	if c.OnUpgradeVaultKey == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnUpgradeVaultKey(vault, password)
}

type ItemStorageMock struct {
	// DeleteItem delete the item from the specified vaultName
	OnDeleteItem func(vault *Vault, item Item) error
	// LoadItem returns a item from the vault decrypting from the underlying storage
	OnLoadItem func(vault *Vault, itemMetadata *Metadata) (Item, error)
	// StoreItem encrypts and encrypts and stores the item into the specified vault
	OnStoreItem func(vault *Vault, item Item) error
}

// DeleteItem implements ItemStorage.
func (c *ItemStorageMock) DeleteItem(vault *Vault, item Item) error {
	if c.OnDeleteItem == nil {
		return ErrCallbackRequired
	}
	return c.OnDeleteItem(vault, item)
}

// LoadItem implements ItemStorage.
func (c *ItemStorageMock) LoadItem(vault *Vault, itemMetadata *Metadata) (Item, error) {
	if c.OnLoadItem == nil {
		return nil, ErrCallbackRequired
	}
	return c.OnLoadItem(vault, itemMetadata)
}

// StoreItem implements ItemStorage.
func (c *ItemStorageMock) StoreItem(vault *Vault, item Item) error {
	if c.OnStoreItem == nil {
		return ErrCallbackRequired
	}
	return c.OnStoreItem(vault, item)
}
