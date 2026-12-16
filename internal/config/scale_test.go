package config

import "testing"

func TestScaleDefaults(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_EVENTS": "", "MERCURY_STORAGE": ""})
	if err != nil {
		t.Fatal(err)
	}
	if c.Events != "memory" || c.Storage.Kind != "fs" {
		t.Fatalf("%q %+v", c.Events, c.Storage)
	}
}

func TestScaleS3(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_EVENTS": "DB", "MERCURY_STORAGE": "s3", "MERCURY_S3_ENDPOINT": "http://minio:9000/",
		"MERCURY_S3_BUCKET": "b", "MERCURY_S3_ACCESS_KEY": "a", "MERCURY_S3_SECRET_KEY": "s", "MERCURY_S3_PREFIX": "/m/"})
	if err != nil {
		t.Fatal(err)
	}
	st := c.Storage
	if c.Events != "db" || st.S3Endpoint != "http://minio:9000" || st.S3Region != "us-east-1" || st.S3Prefix != "m" || !st.S3PathStyle {
		t.Fatalf("%q %+v", c.Events, st)
	}
	// AWS itself (no endpoint) uses virtual-hosted style unless told otherwise.
	c, err = loadWith(t, map[string]string{"MERCURY_STORAGE": "s3", "MERCURY_S3_ENDPOINT": "", "MERCURY_S3_BUCKET": "b",
		"MERCURY_S3_ACCESS_KEY": "a", "MERCURY_S3_SECRET_KEY": "s", "MERCURY_S3_PATH_STYLE": ""})
	if err != nil || c.Storage.S3PathStyle {
		t.Fatalf("%+v %v", c.Storage, err)
	}
}

func TestScaleRejects(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"events":      {"MERCURY_EVENTS": "redis"},
		"storage":     {"MERCURY_STORAGE": "gcs"},
		"no bucket":   {"MERCURY_STORAGE": "s3", "MERCURY_S3_ACCESS_KEY": "a", "MERCURY_S3_SECRET_KEY": "s", "MERCURY_S3_BUCKET": ""},
		"no secret":   {"MERCURY_STORAGE": "s3", "MERCURY_S3_BUCKET": "b", "MERCURY_S3_ACCESS_KEY": "a", "MERCURY_S3_SECRET_KEY": ""},
		"bad address": {"MERCURY_STORAGE": "s3", "MERCURY_S3_BUCKET": "b", "MERCURY_S3_ACCESS_KEY": "a", "MERCURY_S3_SECRET_KEY": "s", "MERCURY_S3_ENDPOINT": "minio:9000"},
	} {
		if _, err := loadWith(t, vars); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPostgresSettings(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_DB": "postgres://u:p@db:5432/m", "MERCURY_DB_MAX_CONNS": "40",
		"MERCURY_DB_MAX_IDLE": "5", "MERCURY_DB_CONN_MAX_LIFETIME": "10m", "MERCURY_DB_ISOLATION": "Repeatable"})
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabasePath != "postgres://u:p@db:5432/m" || c.DBMaxConns != 40 || c.DBMaxIdle != 5 || c.DBConnLifetime.Minutes() != 10 || c.DBIsolation != "repeatable" {
		t.Fatalf("%+v", c)
	}
	for _, bad := range []map[string]string{{"MERCURY_DB_ISOLATION": "chaos"}, {"MERCURY_DB_CONN_MAX_LIFETIME": "soon"}} {
		if _, err := loadWith(t, bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}
