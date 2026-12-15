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

package services

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/agent-manager/agent-manager-service/modkit"
)

func TestScanTokenRoundTrip(t *testing.T) {
	s := workloadSigner(t)
	token, exp, err := s.IssueScanToken(context.Background(), shadowTestOU)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(shadowScanTokenLife), exp, 5*time.Second, "a scan token lives one hour")

	ouID, err := s.VerifyScanToken(token)
	require.NoError(t, err)
	assert.Equal(t, shadowTestOU, ouID)

	var claims shadowScanClaims
	_, _, err = jwt.NewParser().ParseUnverified(token, &claims)
	require.NoError(t, err)
	assert.Equal(t, ShadowScanTokenIssuerName, claims.Issuer)
	assert.Equal(t, jwt.ClaimStrings{ShadowScanTokenAudience}, claims.Audience)
	assert.Equal(t, ShadowScanTokenScope, claims.Scope, "the publish scope alone")
}

func TestIssueScanTokenNeedsAnOrganization(t *testing.T) {
	s := workloadSigner(t)
	for _, ouID := range []string{"", "acme", "*"} {
		_, _, err := s.IssueScanToken(context.Background(), ouID)
		require.Error(t, err, ouID)
	}

	broken := workloadSigner(t)
	broken.activeKeyID = "missing"
	_, _, err := broken.IssueScanToken(context.Background(), shadowTestOU)
	require.ErrorContains(t, err, "active signing key not found")
}

// VerifyScanToken admits only a token this service issued as a scan token: an
// agent token, a workload token or a sign-in token signed with the same key is
// refused, and so is a scan token with any property changed.
func TestVerifyScanTokenRejects(t *testing.T) {
	s := workloadSigner(t)
	valid := func() shadowScanClaims {
		now := time.Now()
		return shadowScanClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer: ShadowScanTokenIssuerName, Subject: shadowTestOU, Audience: jwt.ClaimStrings{ShadowScanTokenAudience},
				IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
			},
			OuID: shadowTestOU, Scope: ShadowScanTokenScope,
		}
	}
	kid := s.keyPairs[s.activeKeyID].KeyID
	_, err := s.VerifyScanToken(signRaw(t, s, valid(), ShadowScanTokenType, kid))
	require.NoError(t, err, "the baseline token is valid")

	expired := valid()
	expired.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	noExpiry := valid()
	noExpiry.ExpiresAt = nil
	otherIssuer := valid()
	otherIssuer.Issuer = "amp-file-auth"
	otherAudience := valid()
	otherAudience.Audience = jwt.ClaimStrings{"urn:wso2:amp"}
	twoAudiences := valid()
	twoAudiences.Audience = jwt.ClaimStrings{ShadowScanTokenAudience, "urn:wso2:amp"}
	moreScopes := valid()
	moreScopes.Scope = ShadowScanTokenScope + " amp:shadow_agent:create"
	otherScope := valid()
	otherScope.Scope = "amp:shadow_agent:create"
	noOrg := valid()
	noOrg.OuID = ""
	notAnOrg := valid()
	notAnOrg.OuID = "acme"

	workload, _, err := s.IssueWorkload(modkit.Workload{Module: "m", Subject: "s", OrgID: shadowTestOU, Scopes: []string{ShadowScanTokenScope}}, time.Minute)
	require.NoError(t, err)

	for name, token := range map[string]string{
		"agent token type":       signRaw(t, s, valid(), "JWT", kid),
		"workload token":         workload,
		"unknown key":            signRaw(t, s, valid(), ShadowScanTokenType, "nope"),
		"expired":                signRaw(t, s, expired, ShadowScanTokenType, kid),
		"no expiry":              signRaw(t, s, noExpiry, ShadowScanTokenType, kid),
		"sign-in issuer":         signRaw(t, s, otherIssuer, ShadowScanTokenType, kid),
		"sign-in audience":       signRaw(t, s, otherAudience, ShadowScanTokenType, kid),
		"two audiences":          signRaw(t, s, twoAudiences, ShadowScanTokenType, kid),
		"more than the scope":    signRaw(t, s, moreScopes, ShadowScanTokenType, kid),
		"another scope":          signRaw(t, s, otherScope, ShadowScanTokenType, kid),
		"no organization":        signRaw(t, s, noOrg, ShadowScanTokenType, kid),
		"organization not an id": signRaw(t, s, notAnOrg, ShadowScanTokenType, kid),
		"not a token":            "not-a-token",
	} {
		_, err := s.VerifyScanToken(token)
		assert.Error(t, err, name)
	}

	// A scan token is not a workload token either.
	scan, _, err := s.IssueScanToken(context.Background(), shadowTestOU)
	require.NoError(t, err)
	_, err = s.VerifyWorkload(scan)
	require.Error(t, err, "a scan token is refused as a workload token")
}
