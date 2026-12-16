package ui

import (
	"errors"
	"fmt"
	"time"

	"apps.z7.ai/usm/internal/usm"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// showChangePasswordDialog shows dialog for changing current vault password
func (a *app) showChangePasswordDialog() {
	if a.vault == nil {
		return
	}

	oldPasswordEntry := widget.NewPasswordEntry()
	oldPasswordEntry.SetPlaceHolder("Current Password")

	newPasswordEntry := widget.NewPasswordEntry()
	newPasswordEntry.SetPlaceHolder("New Password")

	confirmPasswordEntry := widget.NewPasswordEntry()
	confirmPasswordEntry.SetPlaceHolder("Confirm New Password")

	form := container.NewVBox(
		widget.NewLabel("Update the vault master password"),
		oldPasswordEntry,
		newPasswordEntry,
		confirmPasswordEntry,
	)

	dialog.NewCustomConfirm(
		"Change Password",
		"Change",
		"Cancel",
		form,
		func(confirmed bool) {
			if !confirmed {
				return
			}

			if oldPasswordEntry.Text == "" {
				dialog.ShowError(fmt.Errorf("current password is required"), a.win)
				return
			}
			if newPasswordEntry.Text == "" {
				dialog.ShowError(fmt.Errorf("new password is required"), a.win)
				return
			}
			if newPasswordEntry.Text != confirmPasswordEntry.Text {
				dialog.ShowError(fmt.Errorf("new passwords do not match"), a.win)
				return
			}

			progressDialog := dialog.NewCustomWithoutButtons(
				"Changing Password",
				widget.NewProgressBarInfinite(),
				a.win,
			)
			progressDialog.Show()

			go func() {
				newVault, err := a.storage.ChangeVaultPassword(
					a.vault,
					oldPasswordEntry.Text,
					newPasswordEntry.Text,
				)

				fyne.Do(func() {
					progressDialog.Hide()
					if err != nil {
						dialog.ShowError(err, a.win)
						return
					}

					if err := a.adoptRekeyedVault(newVault); err != nil {
						dialog.ShowError(err, a.win)
						return
					}

					dialog.ShowInformation(
						"Password Updated",
						"Vault password changed successfully. Previous version stored as backup.",
						a.win,
					)
				})
			}()
		},
		a.win,
	).Show()
}

// adoptRekeyedVault makes a re-keyed vault the current one and records its new key in the catalogue.
// ATTN: must be called on the main thread (inside fyne.Do or from a widget callback).
func (a *app) adoptRekeyedVault(newVault *usm.Vault) error {
	a.unlockedVault[newVault.Name] = newVault

	// ATTN: the vault view holds the vault it was built with. After a re-key that vault carries the
	// old key, which can no longer read the items, so the view must be rebuilt with the new vault.
	if a.vault != nil && a.vault.Name == newVault.Name {
		a.setVaultView(newVault)
	}

	if a.state.VaultCatalogue == nil {
		a.state.VaultCatalogue = make(map[string]*usm.VaultEntry)
	}
	usm.UpdateVaultCatalogue(a.state.VaultCatalogue, newVault, a.storage)
	a.state.Modified = time.Now().UTC()

	return a.storage.StoreAppState(a.state)
}

// offerVaultKeyUpgrade proposes to re-encrypt a vault that still uses a pre-quantum (X25519 only) key
// with a post-quantum hybrid key. It does nothing for vaults that already use one.
// ATTN: the password is held until the user answers, because re-keying needs it to protect the new key.
// ATTN: must be called on the main thread (inside fyne.Do or from a widget callback).
func (a *app) offerVaultKeyUpgrade(vault *usm.Vault, password string) {
	if vault == nil || vault.Key() == nil || vault.Key().PostQuantum() {
		return
	}

	message := "This vault is encrypted with a key that a future quantum computer could break.\n\n" +
		"Upgrade it now to post-quantum encryption (ML-KEM-768 + X25519)?\n\n" +
		"All items are re-encrypted with a new key and the copy encrypted with the old key is removed. The password stays the same. " +
		"Other devices need this version of USM to open the vault after it syncs."

	confirm := dialog.NewConfirm("Upgrade Vault Encryption", message, func(confirmed bool) {
		if !confirmed {
			return
		}

		progressDialog := dialog.NewCustomWithoutButtons(
			"Upgrading Vault Encryption",
			widget.NewProgressBarInfinite(),
			a.win,
		)
		progressDialog.Show()

		go func() {
			newVault, upgradeErr := a.storage.UpgradeVaultKey(vault, password)

			fyne.Do(func() {
				progressDialog.Hide()

				// ATTN: the vault can be re-keyed even when an error is returned (the old generation
				// could not be removed). The new vault must be adopted in that case too, because the
				// old one can no longer read the items.
				backupLeft := errors.Is(upgradeErr, usm.ErrBackupNotRemoved)
				if upgradeErr != nil && (!backupLeft || newVault == nil) {
					dialog.ShowError(upgradeErr, a.win)
					return
				}

				if err := a.adoptRekeyedVault(newVault); err != nil {
					dialog.ShowError(err, a.win)
					return
				}

				if backupLeft {
					dialog.ShowError(
						fmt.Errorf("the vault now uses post-quantum encryption, but a copy encrypted with the old key is still on disk: %w", upgradeErr),
						a.win,
					)
					return
				}

				dialog.ShowInformation(
					"Vault Encryption Upgraded",
					"The vault now uses post-quantum encryption. The copy encrypted with the old key was removed.",
					a.win,
				)
			})
		}()
	}, a.win)
	confirm.SetConfirmText("Upgrade")
	confirm.SetDismissText("Not Now")
	confirm.Show()
}
