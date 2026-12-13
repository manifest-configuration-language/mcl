package dependency

import "errors"

// Browser builds only read locked repository archives, never network indexes.
func chartArchiveURL(_ []byte, _, _, _ string) (string, error) {
	return "", errors.New("update Helm repository charts with the native CLI")
}
