// Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
//
// Choreo Labs LLC licenses this file to you under the Apache License,
// Version 2.0 (the "License"); you may not use this file except
// in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShadowRunnerClientConflicts(t *testing.T) {
	const scanClient = "amp-shadow-scan-client"
	tests := []struct {
		name     string
		runner   ShadowRunnerConfig
		idp      string
		audience []string
		want     []string
	}{
		{
			name:     "a scan client of its own the audience admits",
			runner:   ShadowRunnerConfig{ClientID: scanClient},
			idp:      "amp-api-client",
			audience: []string{"amp-api-client", scanClient},
		},
		{
			name:     "an audience prefix admits it",
			runner:   ShadowRunnerConfig{ClientID: scanClient},
			idp:      "amp-api-client",
			audience: []string{"amp-shadow-*"},
		},
		{
			name:     "no scan client is not a conflict",
			idp:      "amp-api-client",
			audience: []string{"amp-api-client"},
		},
		{
			name:     "the service's own client",
			runner:   ShadowRunnerConfig{ClientID: " amp-api-client "},
			idp:      "amp-api-client",
			audience: []string{"amp-api-client"},
			want:     []string{"not IDP_CLIENT_ID"},
		},
		{
			name:     "an audience that does not admit it",
			runner:   ShadowRunnerConfig{ClientID: scanClient},
			idp:      "amp-api-client",
			audience: []string{"amp-api-client"},
			want:     []string{"KEY_MANAGER_AUDIENCE must admit SHADOW_RUNNER_CLIENT_ID"},
		},
		{
			name:     "a bare wildcard admits nothing",
			runner:   ShadowRunnerConfig{ClientID: scanClient},
			idp:      "amp-api-client",
			audience: []string{"*", scanClient},
			want:     []string{"KEY_MANAGER_AUDIENCE"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{
				IDP:                      IDPConfig{ClientID: tc.idp},
				ShadowRunner:             tc.runner,
				KeyManagerConfigurations: KeyManagerConfigurations{Audience: tc.audience},
			}
			got := cfg.ShadowRunnerClientConflicts()
			if len(got) != len(tc.want) {
				t.Fatalf("ShadowRunnerClientConflicts() = %q, want %d entries containing %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("conflict %d = %q, want it to contain %q", i, got[i], w)
				}
			}
		})
	}
}

// Direct upload needs a scan token from the sign-in ThunderID (THUNDER_BASE_URL), so it is
// available only while users sign in through it and the scan client is set up.
func TestShadowScanDirectUploadUnavailable(t *testing.T) {
	const scanClient = "amp-shadow-scan-client"
	available := func() Config {
		return Config{
			AuthMode:                 AuthModeIDP,
			IdentityProvider:         IdentityProviderConfig{Bundled: true},
			Thunder:                  ThunderConfig{BaseURL: "http://thunder.amp.localhost:8080/"},
			IDP:                      IDPConfig{ClientID: "amp-api-client"},
			ShadowRunner:             ShadowRunnerConfig{ClientID: scanClient, ClientSecret: "s"},
			KeyManagerConfigurations: KeyManagerConfigurations{Audience: []string{"amp-api-client", scanClient}},
		}
	}
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{name: "signed in through the ThunderID at THUNDER_BASE_URL", change: func(*Config) {}},
		{name: "file sign-in", change: func(c *Config) { c.AuthMode = AuthModeFile }, want: "AUTH_MODE idp"},
		{name: "another identity provider", change: func(c *Config) { c.IdentityProvider.Bundled = false }, want: "not another IDP_ISSUER"},
		{name: "no ThunderID address", change: func(c *Config) { c.Thunder.BaseURL = "" }, want: "THUNDER_BASE_URL"},
		{name: "no scan client", change: func(c *Config) { c.ShadowRunner.ClientID = "" }, want: "SHADOW_RUNNER_CLIENT_ID to be set"},
		{
			name:   "no scan client secret",
			change: func(c *Config) { c.ShadowRunner.ClientSecret = "" },
			want:   "SHADOW_RUNNER_CLIENT_SECRET to be set",
		},
		{
			name:   "the service's own client",
			change: func(c *Config) { c.ShadowRunner.ClientID = "amp-api-client" },
			want:   "not IDP_CLIENT_ID",
		},
		{
			name:   "an audience that does not admit the scan client",
			change: func(c *Config) { c.KeyManagerConfigurations.Audience = []string{"amp-api-client"} },
			want:   "KEY_MANAGER_AUDIENCE",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := available()
			tc.change(&cfg)
			got := cfg.ShadowScanDirectUploadUnavailable()
			if tc.want == "" {
				if got != "" {
					t.Fatalf("ShadowScanDirectUploadUnavailable() = %q, want available", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("ShadowScanDirectUploadUnavailable() = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestShadowScanTokenURL(t *testing.T) {
	cfg := Config{Thunder: ThunderConfig{BaseURL: " http://thunder.amp.localhost:8080/ "}}
	if got, want := cfg.ShadowScanTokenURL(), "http://thunder.amp.localhost:8080/oauth2/token"; got != want {
		t.Errorf("ShadowScanTokenURL() = %q, want %q", got, want)
	}
}

func TestShadowRunnerImage(t *testing.T) {
	// Published builds get the runner's own version, never their own tag.
	pinned := "ghcr.io/wso2/amp-agent-discovery-scanner:" + shadowRunnerVersion
	tests := []struct {
		name    string
		env     string
		version string
		want    string
	}{
		{name: "the env wins, trimmed", env: " registry.example/r:1 ", version: "v1.1.0", want: "registry.example/r:1"},
		{name: "the env wins on a source build", env: "amp-agent-discovery-scanner:dev", version: "dev", want: "amp-agent-discovery-scanner:dev"},
		{name: "release", version: "v1.1.0", want: pinned},
		{name: "release candidate", version: "v1.1.0-rc1", want: pinned},
		{name: "calendar release", env: "   ", version: "v2026.11.0", want: pinned},
		{name: "nightly", version: "0.0.0-dev-20261201", want: pinned},
		{name: "nightly dry run", version: "0.0.0-dryrun-20261201-12345678", want: pinned},
		{name: "dev build", version: "0.0.0-snapshot-20261201-f9f5fc0", want: pinned},
		{name: "source build", version: "dev", want: ""},
		{name: "no version", version: "", want: ""},
		{name: "branch build", version: "main-abc1234", want: ""},
		{name: "no v prefix", version: "1.2.3", want: ""},
		{name: "two-part version", version: "v1.2", want: ""},
		{name: "unknown 0.0.0 kind", version: "0.0.0-local-20261201", want: ""},
		{name: "trailing text", version: "v1.2.3 latest", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shadowRunnerImage(tc.env, tc.version); got != tc.want {
				t.Errorf("shadowRunnerImage(%q, %q) = %q, want %q", tc.env, tc.version, got, tc.want)
			}
		})
	}
}

func TestAudienceAdmits(t *testing.T) {
	tests := []struct {
		name     string
		allowed  []string
		aud      string
		admitted bool
	}{
		{name: "exact entry", allowed: []string{"a", "urn:wso2:cloud"}, aud: "urn:wso2:cloud", admitted: true},
		{name: "exact entry with surrounding whitespace", allowed: []string{" urn:wso2:cloud "}, aud: "urn:wso2:cloud", admitted: true},
		{name: "prefix wildcard", allowed: []string{"urn:wso2:*"}, aud: "urn:wso2:cloud", admitted: true},
		{name: "a longer entry is not a match", allowed: []string{"urn:wso2:cloud:platform-api"}, aud: "urn:wso2:cloud", admitted: false},
		{name: "an exact entry is not a prefix", allowed: []string{"urn:wso2"}, aud: "urn:wso2:cloud", admitted: false},
		{name: "a bare wildcard admits nothing", allowed: []string{"*"}, aud: "urn:wso2:cloud", admitted: false},
		// validateAudience refuses a whole list that holds a bare '*', so a match
		// elsewhere in it does not help.
		{name: "a bare wildcard after a matching entry", allowed: []string{"urn:wso2:cloud", "*"}, aud: "urn:wso2:cloud", admitted: false},
		{name: "a bare wildcard before a matching entry", allowed: []string{"*", "urn:wso2:cloud"}, aud: "urn:wso2:cloud", admitted: false},
		{name: "a bare wildcard with whitespace beside a prefix match", allowed: []string{"urn:wso2:*", " * "}, aud: "urn:wso2:cloud", admitted: false},
		{name: "an empty list admits nothing", allowed: nil, aud: "urn:wso2:cloud", admitted: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := audienceAdmits(tc.allowed, tc.aud); got != tc.admitted {
				t.Errorf("audienceAdmits(%v, %q) = %v, want %v", tc.allowed, tc.aud, got, tc.admitted)
			}
		})
	}
}

func TestOrganizationTokenURL(t *testing.T) {
	const org = "6f1e2c3d-0000-4000-8000-000000000001"
	tests := []struct {
		name     string
		tokenURL string
		ouID     string
		want     string
		wantErr  string
	}{
		{
			name:     "inserts the organization before /oauth2/token",
			tokenURL: "https://platform-idp.example.com/oauth2/token",
			ouID:     org,
			want:     "https://platform-idp.example.com/ou/" + org + "/oauth2/token",
		},
		{
			name:     "keeps a path prefix and port",
			tokenURL: "http://thunder.amp.localhost:8080/tenant/oauth2/token",
			ouID:     org,
			want:     "http://thunder.amp.localhost:8080/tenant/ou/" + org + "/oauth2/token",
		},
		{
			name:     "trims surrounding whitespace from the token URL",
			tokenURL: "  https://idp.example.com/oauth2/token  ",
			ouID:     org,
			want:     "https://idp.example.com/ou/" + org + "/oauth2/token",
		},
		{name: "requires an organization", tokenURL: "https://idp.example.com/oauth2/token", ouID: "", wantErr: "invalid organization ID"},
		{name: "refuses a path separator in the organization", tokenURL: "https://idp.example.com/oauth2/token", ouID: "a/b", wantErr: "invalid organization ID"},
		{name: "refuses a parent segment as the organization", tokenURL: "https://idp.example.com/oauth2/token", ouID: "..", wantErr: "invalid organization ID"},
		{name: "refuses characters that need escaping", tokenURL: "https://idp.example.com/oauth2/token", ouID: "a%2fb", wantErr: "invalid organization ID"},
		{name: "refuses a relative URL", tokenURL: "/oauth2/token", ouID: org, wantErr: "absolute http(s) URL"},
		{name: "refuses a non-http scheme", tokenURL: "ftp://idp.example.com/oauth2/token", ouID: org, wantErr: "absolute http(s) URL"},
		{name: "refuses another token path", tokenURL: "https://idp.example.com/token", ouID: org, wantErr: "must end with /oauth2/token"},
		{name: "refuses a query", tokenURL: "https://idp.example.com/oauth2/token?x=1", ouID: org, wantErr: "query or fragment"},
		{name: "refuses an organization's token endpoint", tokenURL: "https://idp.example.com/ou/other/oauth2/token", ouID: org, wantErr: "not an organization's"},
		{name: "refuses a path ending in /ou", tokenURL: "https://idp.example.com/ou/oauth2/token", ouID: org, wantErr: "not an organization's"},
		{
			name:     "a path segment merely starting with ou is fine",
			tokenURL: "https://idp.example.com/outer/oauth2/token",
			ouID:     org,
			want:     "https://idp.example.com/outer/ou/" + org + "/oauth2/token",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OrganizationTokenURL(tc.tokenURL, tc.ouID)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("OrganizationTokenURL() error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("OrganizationTokenURL() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("OrganizationTokenURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The pinned version must be the one agent_discovery_scanner_image_release.yaml publishes,
// or a published build names an image that does not exist.
func TestShadowRunnerVersionMatchesReleaseConfig(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "release-config.json"))
	if err != nil {
		t.Fatalf("read release-config.json: %v", err)
	}
	var cfg struct {
		ShadowRunner struct {
			Version string `json:"version"`
		} `json:"agent-discovery-scanner"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse release-config.json: %v", err)
	}
	if cfg.ShadowRunner.Version != shadowRunnerVersion {
		t.Errorf("shadowRunnerVersion = %q, but release-config.json \"agent-discovery-scanner\".version = %q; bump them together",
			shadowRunnerVersion, cfg.ShadowRunner.Version)
	}
}

// Agent Manager v1 (main) publishes the same scanner image with versions 0.x.
// A version is published once and never rebuilt, so v2's scanner keeps to
// 2.y.z, where v1 never goes.
func TestShadowRunnerVersionIsV2(t *testing.T) {
	if !strings.HasPrefix(shadowRunnerVersion, "2.") {
		t.Errorf("shadowRunnerVersion = %q; Agent Manager v2's scanner versions are 2.y.z (v1, on main, uses 0.x)", shadowRunnerVersion)
	}
}
