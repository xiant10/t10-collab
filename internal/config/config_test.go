package config

import "testing"

func TestFileLimits(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://x", "AUTH_ISSUER": "http://auth", "AUTH_CLIENT_SECRET": "s"}
	getenv := func(k string) string { return env[k] }
	cfg, err := Load(getenv)
	if err != nil || cfg.FileBytes != 0 || cfg.AccountFileBytes != 0 || cfg.TenantFileBytes != 0 {
		t.Fatalf("defaults = %+v, %v", cfg, err)
	}
	env["COLLAB_FILE_BYTES"], env["COLLAB_ACCOUNT_FILE_BYTES"], env["COLLAB_TENANT_FILE_BYTES"] = "1048576", "10485760", "104857600"
	if cfg, err = Load(getenv); err != nil || cfg.FileBytes != 1<<20 || cfg.AccountFileBytes != 10<<20 || cfg.TenantFileBytes != 100<<20 {
		t.Fatalf("set = %+v, %v", cfg, err)
	}
	for _, bad := range []string{"0", "-1", "5MB"} {
		env["COLLAB_FILE_BYTES"] = bad
		if _, err := Load(getenv); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
