package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/keycloak/terraform-provider-keycloak/keycloak"
)

func TestAccKeycloakKubernetesIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_kubernetes_identity_provider",
		`issuer = "https://first.example.com"`,
		`issuer = "https://second.example.com"`)
}

func TestAccKeycloakOidcFacebookIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_facebook_identity_provider", testKeycloakIdentityProvider_client, testKeycloakIdentityProvider_client)
}

func TestAccKeycloakOidcGithubIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_github_identity_provider", testKeycloakIdentityProvider_client, testKeycloakIdentityProvider_client)
}

func TestAccKeycloakOidcGoogleIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_google_identity_provider", testKeycloakIdentityProvider_client, testKeycloakIdentityProvider_client)
}

func TestAccKeycloakOidcIdentityProvider_updateCommonSettings(t *testing.T) {
	urls := func(host string) string {
		return testKeycloakIdentityProvider_client + fmt.Sprintf(`
	authorization_url  = "https://%[1]s.example.com/auth"
	token_url          = "https://%[1]s.example.com/token"
	user_info_url      = "https://%[1]s.example.com/info"
	logout_url         = "https://%[1]s.example.com/logout"
	jwks_url           = "https://%[1]s.example.com/jwks"
	validate_signature = true`, host)
	}
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_identity_provider", urls("first"), urls("second"))
}

func TestAccKeycloakOidcMicrosoftIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_microsoft_identity_provider", testKeycloakIdentityProvider_client, testKeycloakIdentityProvider_client)
}

func TestAccKeycloakOidcOpenshiftV4IdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_oidc_openshift_v4_identity_provider",
		testKeycloakIdentityProvider_client+`
	base_url = "https://first.example.com"`,
		testKeycloakIdentityProvider_client+`
	base_url = "https://second.example.com"`)
}

func TestAccKeycloakSamlIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_saml_identity_provider",
		`entity_id = "first"
	single_sign_on_service_url = "https://first.example.com"`,
		`entity_id = "second"
	single_sign_on_service_url = "https://second.example.com"`)
}

func TestAccKeycloakSpiffeIdentityProvider_updateCommonSettings(t *testing.T) {
	testAccKeycloakIdentityProviderUpdateCommonSettings(t, "keycloak_spiffe_identity_provider",
		`trust_domain = "spiffe://first.example.com"
	bundle_endpoint = "https://first.example.com"`,
		`trust_domain = "spiffe://second.example.com"
	bundle_endpoint = "https://second.example.com"`)
}

const testKeycloakIdentityProvider_client = `client_id = "id"
	client_secret = "secret"`

// testAccKeycloakIdentityProviderUpdateCommonSettings creates an identity provider with all settings that every type has. Then it changes
// all of them, and links the identity provider to another organization.
func testAccKeycloakIdentityProviderUpdateCommonSettings(t *testing.T, resourceType, settingsBefore, settingsAfter string) {
	// org_domain and org_redirect_mode_email_matches
	skipIfVersionIsLessThan(testCtx, t, keycloakClient, keycloak.Version_26_8)
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	alias := acctest.RandomWithPrefix("tf-acc")
	name := resourceType + ".idp"

	check := func(settings map[string]string, organization string) resource.TestCheckFunc {
		checks := []resource.TestCheckFunc{
			resource.TestCheckResourceAttrPair(name, "organization_id", organization, "id"),
			testAccCheckKeycloakIdentityProviderLinkOrganization(name),
		}
		for k, v := range settings {
			checks = append(checks, resource.TestCheckResourceAttr(name, k, v))
		}
		return resource.ComposeTestCheckFunc(checks...)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakSocialIdentityProviderDestroy(resourceType),
		Steps: []resource.TestStep{
			{
				Config: testKeycloakIdentityProvider_commonSettings(realm, alias, resourceType, settingsBefore, 0, true, "browser", "FORCE"),
				Check: check(map[string]string{
					"allow_admin_role_mapping":        "true",
					"authenticate_by_default":         "true",
					"display_name":                    "Display name 0",
					"enabled":                         "true",
					"extra_config.example":            "value 0",
					"first_broker_login_flow_alias":   "browser",
					"gui_order":                       "0",
					"link_only":                       "true",
					"org_domain":                      "example0.com",
					"org_redirect_mode_email_matches": "true",
					"post_broker_login_flow_alias":    "browser",
					"store_token":                     "true",
					"sync_mode":                       "FORCE",
					"trust_email":                     "true",
				}, "keycloak_organization.organization.0"),
			},
			{
				Config: testKeycloakIdentityProvider_commonSettings(realm, alias, resourceType, settingsAfter, 1, false, "registration", "IMPORT"),
				Check: check(map[string]string{
					"allow_admin_role_mapping":        "false",
					"authenticate_by_default":         "false",
					"display_name":                    "Display name 1",
					"enabled":                         "false",
					"extra_config.example":            "value 1",
					"first_broker_login_flow_alias":   "registration",
					"gui_order":                       "1",
					"link_only":                       "false",
					"org_domain":                      "example1.com",
					"org_redirect_mode_email_matches": "false",
					"post_broker_login_flow_alias":    "registration",
					"store_token":                     "false",
					"sync_mode":                       "IMPORT",
					"trust_email":                     "false",
				}, "keycloak_organization.organization.1"),
			},
			{
				ResourceName:        name,
				ImportState:         true,
				ImportStateIdPrefix: realm + "/",
				ImportStateVerify:   true,
				// Keycloak doesn't return secrets, and some resources don't read the other ones back
				ImportStateVerifyIgnore: []string{"client_secret", "accepts_prompt_none_forward_from_client", "default_scopes", "extra_config", "organization_id", "provider_id"},
			},
		},
	})
}

func testKeycloakIdentityProvider_commonSettings(realm, alias, resourceType, settings string, index int, enabled bool, flow, syncMode string) string {
	return fmt.Sprintf(`
resource "keycloak_realm" "realm" {
	realm                 = "%[1]s"
	organizations_enabled = true
}

resource "keycloak_organization" "organization" {
	count = 2

	realm   = keycloak_realm.realm.id
	name    = "organization-${count.index}"
	enabled = true

	domain {
		name     = "example${count.index}.com"
		verified = true
	}
}

resource "%[3]s" "idp" {
	realm           = keycloak_realm.realm.id
	alias           = "%[2]s"
	organization_id = keycloak_organization.organization[%[5]d].id
	org_domain      = "example%[5]d.com"

	display_name                  = "Display name %[5]d"
	gui_order                     = "%[5]d"
	sync_mode                     = "%[8]s"
	first_broker_login_flow_alias = "%[7]s"
	post_broker_login_flow_alias  = "%[7]s"

	allow_admin_role_mapping        = %[6]t
	authenticate_by_default         = %[6]t
	enabled                         = %[6]t
	link_only                       = %[6]t
	org_redirect_mode_email_matches = %[6]t
	store_token                     = %[6]t
	trust_email                     = %[6]t

	extra_config = {
		example = "value %[5]d"
	}

	%[4]s
}
	`, realm, alias, resourceType, settings, index, enabled, flow, syncMode)
}
