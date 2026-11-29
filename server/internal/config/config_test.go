package config

import "testing"

func TestLoadRejectsUnsafeWorkerCountAndMissingPassword(t *testing.T) {
	for k, v := range map[string]string{"APP_PASSWORD": "test", "DATABASE_URL": "postgres://db", "SFTP_HOST": "sftp", "SFTP_USERNAME": "test", "SFTP_PASSWORD": "test", "MAX_PARALLEL_DOWNLOADS": "3"} {
		t.Setenv(k, v)
	}
	if _, err := Load(); err == nil {
		t.Fatal("accepted more than two download workers")
	}
	t.Setenv("MAX_PARALLEL_DOWNLOADS", "1")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_PASSWORD", "")
	if _, err := Load(); err == nil {
		t.Fatal("accepted empty app password")
	}
}
