package config

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isSecretTag(name string) bool {
	return name == "api_key" || name == "token" || name == "oauth_token" || strings.HasSuffix(name, "_api_key")
}

func TestSecretValuesCoversEverySecretField(t *testing.T) {
	var cfg Config

	want := fillTagged(reflect.ValueOf(&cfg).Elem(), isSecretTag, func(n int) string { return "secret-value-" + strconv.Itoa(n) })
	require.NotEmpty(t, want)

	assert.ElementsMatch(t, want, cfg.SecretValues())
}

func TestSecretValuesSkipsEmpty(t *testing.T) {
	assert.Empty(t, (&Config{}).SecretValues())
}

// TestSecretValuesRemovedAAKey: a leftover aa_api_key string is still a secret
// in the file; another shape holds no secret value.
func TestSecretValuesRemovedAAKey(t *testing.T) {
	others := []string{"ghp_test", "0123456789abcdef0123456789abcdef"}

	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{"string", "aa-made-up-secret-v1", append([]string{"aa-made-up-secret-v1"}, others...)},
		{"empty string", `""`, others},
		{"null", "null", others},
		{"number", "4242", others},
		{"list", `["aa-made-up-in-list"]`, others},
		{"map", `{k: aa-made-up-in-map}`, others},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadConfigFromYAML(t, "backends:\n  agent:\n    url: http://localhost:9090\n"+
				"    api_key: \"0123456789abcdef0123456789abcdef\"\n    aa_api_key: "+tc.value+"\n")

			assert.ElementsMatch(t, tc.want, cfg.SecretValues())
		})
	}
}
