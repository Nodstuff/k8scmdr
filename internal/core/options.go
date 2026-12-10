package core

// TenantOptions: extensions to create in the tenant's database.
func (postgres) TenantOptions(t *Tenant, opts map[string]any) error {
	var o struct {
		Extensions []string `json:"extensions"`
	}
	if err := decodeOptions("postgres", opts, &o); err != nil {
		return err
	}
	t.Extensions = append(t.Extensions, o.Extensions...)
	return nil
}

// TenantOptions: maxMem and maxFile, the account's JetStream quota (default
// 64M and 1G). Memory-backed streams and KV buckets reserve their full
// MaxBytes against maxMem when they are created.
func (natsProvider) TenantOptions(t *Tenant, opts map[string]any) error {
	var o struct {
		MaxMem  string `json:"maxMem"`
		MaxFile string `json:"maxFile"`
	}
	if err := decodeOptions("nats", opts, &o); err != nil {
		return err
	}
	if o.MaxMem != "" {
		t.JetStreamMaxMem = o.MaxMem
	}
	if o.MaxFile != "" {
		t.JetStreamMaxFile = o.MaxFile
	}
	return nil
}

// TenantOptions: public (a PKCE client with no secret) and redirectURIs.
func (dex) TenantOptions(t *Tenant, opts map[string]any) error {
	var o struct {
		Public       bool     `json:"public"`
		RedirectURIs []string `json:"redirectURIs"`
	}
	if err := decodeOptions("dex", opts, &o); err != nil {
		return err
	}
	t.Public = t.Public || o.Public
	t.RedirectURIs = append(t.RedirectURIs, o.RedirectURIs...)
	return nil
}
