package keys

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/util/test"
)

func TestParseKeysConfig(t *testing.T) {

	key := `-----BEGIN PUBLIC KEY----- MIICIjANBgkqhkiG9w0BAQEFAAOCAg8AMIICCgKCAgEA7nJwME0QNM6g0Ou9Sylj lcIY4cnBcs8oWVHe74bJ7JTgYmDOk2CA14RE3wJNkUKERP/cRdesKDA/BToJXJUr oYvhjXxUYn+i3wK5vOGRY9WUtTF9paIIpIV4USUOwDh3ufhA9K3tyh+ZVsqn80em 0Lj2ME0EgScuk6u0/UYjjNvcmnQl+uDmghG8xBZh7TZW2+aceMwlb4LJIP36VRhg jKQGIxg2rW8ROXgJaFbNRCbiOUUqlq9SUZuhHo8TNOARXXxp9R4Fq7Cl7ZbwWtNP wAtM1y+Z+iyu/i91m0YLlU2XBOGLu9IA8IZjPlbCnk/SygpV9NNwTY9DSQ0QfXcP TGlsbFwzRzTlhH25wEl3j+2Ub9w/NX7Yo+j/Ei9eGZ8cq0bcvEwDeIo98HeNZWrL UUArayRYvh8zutOlzqehw8waFk9AxpfEp9oWekSz8gZw9OL773EhnglYxxjkPHNz k66CufLuTEf6uE9NLE5HnlQMbiqBFirIyAWGKyU3v2tphKvcogxmzzWA51p0GY0l GZvlLNt2NrJv2oGecyl3BLqHnBi+rGAosa/8XgfQT8RIk7YR/tDPDmPfaqSIc0po +NcHYEH82Yv+gfKSK++1fyssGCsSRJs8PFMuPGgv62fFrE/EHSsHJaNWojSYce/T rxm2RaHhw/8O4oKcfrbaRf8CAwEAAQ== -----END PUBLIC KEY-----`

	config := fmt.Sprintf(`{"foo": {"algorithm": "HS256", "key": "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ"},
			  				"bar": {"key": %v}
				}`, key)

	tests := map[string]struct {
		input   string
		result  map[string]*Config
		wantErr bool
		err     error
	}{
		"valid_config_one_key": {
			`{"foo": {"algorithm": "HS256", "key": "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ"}}`,
			map[string]*Config{"foo": {Key: "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ", Algorithm: "HS256"}},
			false, nil,
		},
		"valid_config_two_key": {
			config,
			map[string]*Config{
				"foo": {Key: "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ", Algorithm: "HS256"},
				"bar": {Key: key, Algorithm: "RS256"},
			},
			false, nil,
		},
		"invalid_config_no_key": {
			`{"foo": {"algorithm": "HS256"}}`,
			nil,
			true, errors.New("invalid keys configuration: no keys provided for key ID foo"),
		},
		"valid_config_default_alg": {
			`{"foo": {"key": "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ"}}`,
			map[string]*Config{"foo": {Key: "FdFYFzERwC2uCBB46pZQi4GG85LujR8obt-KWRBICVQ", Algorithm: "RS256"}},
			false, nil,
		},
		"invalid_raw_key_config": {
			`{"bar": [1,2,3]}`,
			nil,
			true, errors.New("json: cannot unmarshal array into Go value of type keys.Config"),
		},
		"invalid_raw_config": {
			`[1,2,3]`,
			nil,
			true, errors.New("json: cannot unmarshal array into Go value of type"),
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			kc, err := ParseKeysConfig([]byte(tc.input))
			if tc.wantErr {
				if err == nil {
					t.Fatal("Expected error but got nil")
				}

				if tc.err != nil {
					exp := tc.err.Error()
					got := err.Error()

					if !strings.HasPrefix(got, exp) {
						t.Fatalf("Expected error message %v but got %v", exp, got)
					}
				}
			} else if err != nil {
				t.Fatalf("Unexpected error %v", err)
			}

			if !maps.EqualFunc(kc, tc.result, (*Config).Equal) {
				t.Fatalf("Expected key config %v but got %v", tc.result, kc)
			}
		})
	}
}

func TestNewKeyConfig(t *testing.T) {
	publicKey := `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA9KaakMv1XKKDaSch3PFR
3a27oaHp1GNTTNqvb1ZaHZXp+wuhYDwc/MTE67x9GCifvQBWzEGorgTq7aisiOyl
vKifwz6/wQ+62WHKG/sqKn2Xikp3P63aBIPlZcHbkyyRmL62yeyuzYoGvLEYel+m
z5SiKGBwviSY0Th2L4e5sGJuk2HOut6emxDi+E2Fuuj5zokFJvIT6Urlq8f3h6+l
GeR6HUOXqoYVf7ff126GP7dticTVBgibxkkuJFmpvQSW6xmxruT4k6iwjzbZHY7P
ypZ/TdlnuGC1cOpAVyU7k32IJ9CRbt3nwEf5U54LRXLLQjFixWZHwKdDiMTF4ws0
+wIDAQAB
-----END PUBLIC KEY-----`

	files := map[string]string{
		"public.pem": publicKey,
	}

	test.WithTempFS(files, func(rootDir string) {

		kc, err := NewKeyConfig(filepath.Join(rootDir, "public.pem"), "RS256", "read")
		if err != nil {
			t.Fatalf("Unexpected error %v", err)
		}

		expected := &Config{
			Key:       publicKey,
			Algorithm: "RS256",
			Scope:     "read",
		}

		if !kc.Equal(expected) {
			t.Fatalf("Expected key config %v but got %v", expected, kc)
		}

		// secret provided on command-line
		kc, err = NewKeyConfig(publicKey, "HS256", "")
		if err != nil {
			t.Fatalf("Unexpected error %v", err)
		}

		expected = &Config{
			Key:       publicKey,
			Algorithm: "HS256",
			Scope:     "",
		}

		if !kc.Equal(expected) {
			t.Fatalf("Expected key config %v but got %v", expected, kc)
		}
	})
}

func TestNewKeyConfigFileError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("cannot run as root")
	}
	publicKey := `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA9KaakMv1XKKDaSch3PFR
3a27oaHp1GNTTNqvb1ZaHZXp+wuhYDwc/MTE67x9GCifvQBWzEGorgTq7aisiOyl
vKifwz6/wQ+62WHKG/sqKn2Xikp3P63aBIPlZcHbkyyRmL62yeyuzYoGvLEYel+m
z5SiKGBwviSY0Th2L4e5sGJuk2HOut6emxDi+E2Fuuj5zokFJvIT6Urlq8f3h6+l
GeR6HUOXqoYVf7ff126GP7dticTVBgibxkkuJFmpvQSW6xmxruT4k6iwjzbZHY7P
ypZ/TdlnuGC1cOpAVyU7k32IJ9CRbt3nwEf5U54LRXLLQjFixWZHwKdDiMTF4ws0
+wIDAQAB
-----END PUBLIC KEY-----`

	files := map[string]string{
		"public.pem": publicKey,
	}

	test.WithTempFS(files, func(rootDir string) {

		// simulate error while reading file
		err := os.Chmod(filepath.Join(rootDir, "public.pem"), 0111)
		if err != nil {
			t.Fatalf("Unexpected error %v", err)
		}

		_, err = NewKeyConfig(filepath.Join(rootDir, "public.pem"), "RS256", "read")
		if err == nil {
			t.Fatal("Expected error but got nil")
		}
	})
}

func TestKeyConfigEqual(t *testing.T) {
	tests := map[string]struct {
		a   *Config
		b   *Config
		exp bool
	}{
		"equal": {
			&Config{
				Key:       "foo",
				Algorithm: "RS256",
				Scope:     "read",
			},
			&Config{
				Key:       "foo",
				Algorithm: "RS256",
				Scope:     "read",
			},
			true,
		},
		"not_equal": {
			&Config{
				Key:       "foo",
				Algorithm: "RS256",
				Scope:     "read",
			},
			&Config{
				Key:       "foo",
				Algorithm: "RS256",
				Scope:     "write",
			},
			false,
		},
		"not_equal_key_file": {
			&Config{
				KeyFile:   "/etc/opa/keys/a.pem",
				Algorithm: "RS256",
				Scope:     "read",
			},
			&Config{
				KeyFile:   "/etc/opa/keys/b.pem",
				Algorithm: "RS256",
				Scope:     "read",
			},
			false,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			actual := tc.a.Equal(tc.b)

			if actual != tc.exp {
				t.Fatalf("Expected config equal result %v but got %v", tc.exp, actual)
			}
		})
	}
}

func TestParseKeysConfigKeyFile(t *testing.T) {
	t.Run("valid_key_file", func(t *testing.T) {
		raw := []byte(`{"discovery_key": {"key_file": "/etc/opa/keys/discovery_signing_key.pem", "algorithm": "RS256"}}`)
		parsed, err := ParseKeysConfig(raw)
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		got := parsed["discovery_key"]
		exp := &Config{
			KeyFile:   "/etc/opa/keys/discovery_signing_key.pem",
			Algorithm: "RS256",
		}
		if !got.Equal(exp) {
			t.Fatalf("Expected %+v, got %+v", exp, got)
		}
	})

	t.Run("valid_key_file_default_algorithm", func(t *testing.T) {
		raw := []byte(`{"discovery_key": {"key_file": "/etc/opa/keys/discovery_signing_key.pem"}}`)
		parsed, err := ParseKeysConfig(raw)
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		got := parsed["discovery_key"]
		exp := &Config{
			KeyFile:   "/etc/opa/keys/discovery_signing_key.pem",
			Algorithm: defaultSigningAlgorithm,
		}
		if !got.Equal(exp) {
			t.Fatalf("Expected %+v, got %+v", exp, got)
		}
	})

	t.Run("both_key_and_key_file", func(t *testing.T) {
		raw := []byte(`{"foo": {"key": "secret", "key_file": "/etc/opa/keys/discovery_signing_key.pem", "algorithm": "HS256"}}`)
		_, err := ParseKeysConfig(raw)
		if err == nil {
			t.Fatal("Expected error but got nil")
		}
		exp := "invalid keys configuration: both key and key_file provided for key ID foo"
		if err.Error() != exp {
			t.Fatalf("Expected error %q, got %q", exp, err.Error())
		}
	})
}

func TestConfigVerificationKey(t *testing.T) {
	t.Run("inline_key", func(t *testing.T) {
		cfg := &Config{Key: "inline-secret", Algorithm: "HS256"}
		got, err := cfg.VerificationKey()
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if got != "inline-secret" {
			t.Fatalf("Expected inline-secret, got %q", got)
		}
	})

	t.Run("key_file_reread_on_rotation", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "public.pem")
		if err := os.WriteFile(keyPath, []byte("key-v1"), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg := &Config{KeyFile: keyPath, Algorithm: "RS256"}
		got, err := cfg.VerificationKey()
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if got != "key-v1" {
			t.Fatalf("Expected key-v1, got %q", got)
		}

		if err := os.WriteFile(keyPath, []byte("key-v2"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err = cfg.VerificationKey()
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if got != "key-v2" {
			t.Fatalf("Expected key-v2 after rotation, got %q", got)
		}
	})

	t.Run("missing_key_file", func(t *testing.T) {
		cfg := &Config{KeyFile: filepath.Join(t.TempDir(), "missing.pem"), Algorithm: "RS256"}
		_, err := cfg.VerificationKey()
		if !os.IsNotExist(err) {
			t.Fatalf("Expected not-exist error, got %v", err)
		}
	})

	t.Run("both_key_and_key_file", func(t *testing.T) {
		cfg := &Config{Key: "secret", KeyFile: "/tmp/key.pem", Algorithm: "HS256"}
		if _, err := cfg.VerificationKey(); err == nil {
			t.Fatal("Expected error when both key and key_file are set")
		}
	})
}
