//go:build !linux && !darwin

package qbase

import "github.com/16deng/bean-agent/internal/domain"

type Vault struct{}

func Open(string) (*Vault, error) { return nil, domain.Unavailable }
func (v *Vault) Close() error     { return nil }
func (v *Vault) Identity() string { return "" }
func (v *Vault) Protocol() string { return "" }
func (v *Vault) Name() string     { return "" }

func (v *Vault) Inspect(string, string, string) (Inspection, error) {
	return Inspection{}, domain.Unavailable
}

func (v *Vault) CheckDisjointDirs(string, string) error {
	return domain.Unavailable
}

func (v *Vault) ReadSourceFile(string, int) ([]byte, error) {
	return nil, domain.Unavailable
}

func (v *Vault) ReadSource(string, string, int) ([]byte, error) {
	return nil, domain.Unavailable
}

func (v *Vault) CheckOutputSubdir(string, string) error {
	return domain.Unavailable
}

func (v *Vault) PublishOutput(string, string, string, []byte, int) (PublishReceipt, error) {
	return PublishReceipt{}, domain.Unavailable
}
