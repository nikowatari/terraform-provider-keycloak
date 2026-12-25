package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Objects for fields that no acceptance test sets, and pairs of objects, so that references can be changed from one
// existing object to another one. The checked object of a pair has to be created last.

func fcObjects(t *testing.T, realmSettings, config string) {
	t.Parallel()
	name := "tf-acc-" + strings.ToLower(strings.TrimPrefix(t.Name(), "TestAcc"))
	realm := fmt.Sprintf("resource \"keycloak_realm\" \"r\" {\n  realm = %q\n%s\n}\n", name, realmSettings)
	resource.Test(t, resource.TestCase{ProtoV5ProviderFactories: testAccProtoV5ProviderFactories, Steps: []resource.TestStep{{Config: realm + config}}})
}

// fcIdentityProvider creates two identity providers of the same type, for two organizations.
func fcIdentityProvider(t *testing.T, name, settings string) {
	alias := strings.ReplaceAll(name, "_", "")
	with := func(x string) string { return strings.ReplaceAll(settings, "%s", x) }
	fcObjects(t, "  organizations_enabled = true", fmt.Sprintf(`
resource "keycloak_organization" "o" {
  count   = 2
  realm   = keycloak_realm.r.id
  name    = "o${count.index}"
  enabled = true
  domain {
    name     = "example${count.index}.com"
    verified = true
  }
}

resource "keycloak_%[1]s_identity_provider" "first" {
  realm           = keycloak_realm.r.id
  alias           = "%[2]sfirst"
  organization_id = keycloak_organization.o[0].id
  org_domain      = "example0.com"
  %[3]s
}

resource "keycloak_%[1]s_identity_provider" "second" {
  realm                           = keycloak_realm.r.id
  alias                           = "%[2]ssecond"
  display_name                    = "Example"
  enabled                         = false
  allow_admin_role_mapping        = true
  authenticate_by_default         = true
  link_only                       = true
  store_token                     = true
  trust_email                     = true
  gui_order                       = "5"
  first_broker_login_flow_alias   = "registration"
  post_broker_login_flow_alias    = "browser"
  sync_mode                       = "FORCE"
  organization_id                 = keycloak_organization.o[1].id
  org_domain                      = "example1.com"
  org_redirect_mode_email_matches = true
  extra_config                    = { check = "value" }
  %[4]s

  depends_on = [keycloak_%[1]s_identity_provider.first]
}
`, name, alias, with("first"), with("second")))
}

const fcClientSecret = `
  client_id                = "c"
  client_secret_wo         = "secret"
  client_secret_wo_version = "a"
`

func TestAccFieldCheckKubernetesIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "kubernetes", `issuer = "https://%s.example.com"`)
}

func TestAccFieldCheckSpiffeIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "spiffe", `trust_domain = "spiffe://%s.example.com"
  bundle_endpoint = "https://example.com/bundle"`)
}

func TestAccFieldCheckSamlIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "saml", `entity_id = "e"
  single_sign_on_service_url = "https://example.com/sso"`)
}

func TestAccFieldCheckOidcIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc", fcClientSecret+`
  authorization_url  = "https://example.com/auth"
  token_url          = "https://example.com/token"
  user_info_url      = "https://example.com/info"
  logout_url         = "https://example.com/logout"
  jwks_url           = "https://example.com/jwks"
  validate_signature = true`)
}

func TestAccFieldCheckOidcGoogleIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc_google", fcClientSecret)
}

func TestAccFieldCheckOidcGithubIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc_github", fcClientSecret)
}

func TestAccFieldCheckOidcFacebookIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc_facebook", fcClientSecret)
}

func TestAccFieldCheckOidcMicrosoftIdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc_microsoft", fcClientSecret)
}

func TestAccFieldCheckOidcOpenshiftV4IdentityProvider(t *testing.T) {
	fcIdentityProvider(t, "oidc_openshift_v4", fcClientSecret+`
  base_url = "https://example.com"`)
}

const fcAuthorizationClients = `
resource "keycloak_openid_client" "c" {
  count                    = 2
  realm_id                 = keycloak_realm.r.id
  client_id                = "c${count.index}"
  access_type              = "CONFIDENTIAL"
  service_accounts_enabled = true
  authorization {
    policy_enforcement_mode = "ENFORCING"
  }
}

resource "keycloak_group" "g" {
  count    = 2
  realm_id = keycloak_realm.r.id
  name     = "g${count.index}"
}

resource "keycloak_role" "o" {
  count    = 4
  realm_id = keycloak_realm.r.id
  name     = "o${count.index}"
}

resource "keycloak_user" "u" {
  count            = 2
  realm_id         = keycloak_realm.r.id
  username         = "user${count.index}"
  required_actions = [["VERIFY_EMAIL", "UPDATE_PROFILE"], ["UPDATE_PASSWORD"]][count.index]
}

resource "keycloak_openid_client_scope" "s" {
  count    = 2
  realm_id = keycloak_realm.r.id
  name     = "s${count.index}"
}
`

func TestAccFieldCheckAuthorization(t *testing.T) {
	config := fcAuthorizationClients + `
resource "keycloak_openid_client_user_policy" "p" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "p${count.index}"
  decision_strategy  = "UNANIMOUS"
  logic              = "NEGATIVE"
  description        = "text"
  users              = [keycloak_user.u[count.index].id]
}

resource "keycloak_openid_client_authorization_scope" "s" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "s${count.index}"
}

resource "keycloak_openid_client_authorization_resource" "w" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "w${count.index}"
  scopes             = [keycloak_openid_client_authorization_scope.s[count.index].name]
}
`
	policy := func(kind, first, second string) {
		for i, settings := range []string{first, second} {
			depends := ""
			if i == 1 {
				depends = fmt.Sprintf("depends_on = [keycloak_openid_client_%s.x0]", kind)
			}
			strategy := "decision_strategy  = \"UNANIMOUS\"\n  logic              = \"NEGATIVE\""
			if kind == "authorization_permission" {
				strategy = "decision_strategy  = \"CONSENSUS\""
			}
			config += fmt.Sprintf(`
resource "keycloak_openid_client_%[1]s" "x%[2]d" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[%[2]d].resource_server_id
  name               = "%[1]s%[2]d"
  description        = "text"
  %[3]s
  %[4]s
  %[5]s
}
`, kind, i, strategy, settings, depends)
		}
	}
	policy("client_policy", "clients = [keycloak_openid_client.c[0].id]", "clients = [keycloak_openid_client.c[1].id]")
	policy("regex_policy", "target_claim = \"a\"\n  pattern = \"b\"", "target_claim = \"email\"\n  pattern = \"a.*\"\n  target_context_attributes = true")
	policy("time_policy", `not_before = "2030-01-01 01:01:11"
  not_on_or_after = "2030-02-01 01:01:11"`, `not_before      = "2031-01-01 01:01:11"
  not_on_or_after = "2032-01-01 01:01:11"
  day_month       = "1"
  day_month_end   = "2"
  year            = "2030"
  year_end        = "2031"
  month           = "1"
  month_end       = "5"
  hour            = "1"
  hour_end        = "5"
  minute          = "10"
  minute_end      = "30"`)
	for _, x := range []struct{ kind, format string }{
		{"role_policy", "type = \"role\"\n  role {\n    id       = keycloak_role.o[%d].id\n    required = false\n  }"},
		{"group_policy", "groups {\n    id              = keycloak_group.g[%[1]d].id\n    path            = keycloak_group.g[%[1]d].path\n    extend_children = false\n  }"},
		{"authorization_client_scope_policy", "scope {\n    id       = keycloak_openid_client_scope.s[%d].id\n    required = false\n  }"},
	} {
		policy(x.kind, fmt.Sprintf(x.format, 0), fmt.Sprintf(x.format, 1))
	}
	config += `
resource "keycloak_openid_client_aggregate_policy" "x0" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "a0"
  decision_strategy  = "UNANIMOUS"
  policies           = [keycloak_openid_client_user_policy.p[0].id]
  logic              = "NEGATIVE"
}

resource "keycloak_openid_client_aggregate_policy" "x1" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "a1"
  decision_strategy  = "UNANIMOUS"
  description        = "text"
  logic              = "NEGATIVE"
  policies           = keycloak_openid_client_user_policy.p[*].id
  depends_on         = [keycloak_openid_client_aggregate_policy.x0]
}

resource "keycloak_openid_client_authorization_permission" "x0" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "e0"
  type               = "scope"
  policies           = [keycloak_openid_client_user_policy.p[0].id]
  scopes             = [keycloak_openid_client_authorization_scope.s[0].id]
}

resource "keycloak_openid_client_authorization_permission" "x1" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "e1"
  type               = "scope"
  decision_strategy  = "CONSENSUS"
  description        = "text"
  policies           = keycloak_openid_client_user_policy.p[*].id
  scopes             = keycloak_openid_client_authorization_scope.s[*].id
  depends_on         = [keycloak_openid_client_authorization_permission.x0]
}
`
	fcObjects(t, "", config)
}

func TestAccFieldCheckResourcePermission(t *testing.T) {
	fcObjects(t, "", fcAuthorizationClients+`
resource "keycloak_openid_client_user_policy" "p" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "p${count.index}"
  decision_strategy  = "UNANIMOUS"
  logic              = "POSITIVE"
  users              = [keycloak_user.u[count.index].id]
}

resource "keycloak_openid_client_authorization_resource" "w" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "w${count.index}"
}

resource "keycloak_openid_client_authorization_permission" "x0" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "e0"
  resources          = [keycloak_openid_client_authorization_resource.w[0].id]
}

resource "keycloak_openid_client_authorization_permission" "x1" {
  realm_id           = keycloak_realm.r.id
  resource_server_id = keycloak_openid_client.c[0].resource_server_id
  name               = "e1"
  policies           = keycloak_openid_client_user_policy.p[*].id
  resources          = keycloak_openid_client_authorization_resource.w[*].id
  depends_on         = [keycloak_openid_client_authorization_permission.x0]
}
`)
}

func TestAccFieldCheckMappers(t *testing.T) {
	config := fcAuthorizationClients + `
resource "keycloak_saml_client_scope" "s" {
  realm_id = keycloak_realm.r.id
  name     = "saml"
}

resource "keycloak_role" "x" {
  realm_id        = keycloak_realm.r.id
  name            = "x"
  description     = "text"
  composite_roles = keycloak_role.o[*].id
}

resource "keycloak_role" "client" {
  count     = 2
  realm_id  = keycloak_realm.r.id
  client_id = keycloak_openid_client.c[1].id
  name      = "client${count.index}"
}

resource "keycloak_openid_client_service_account_role" "x" {
  realm_id                = keycloak_realm.r.id
  service_account_user_id = keycloak_openid_client.c[0].service_account_user_id
  client_id               = keycloak_openid_client.c[1].id
  role                    = keycloak_role.client[0].name
}

resource "keycloak_openid_client_service_account_realm_role" "x" {
  realm_id                = keycloak_realm.r.id
  service_account_user_id = keycloak_openid_client.c[0].service_account_user_id
  role                    = keycloak_role.o[0].name
}

resource "keycloak_oidc_google_identity_provider" "g" {
  realm         = keycloak_realm.r.id
  client_id     = "c"
  client_secret = "s"
}

resource "keycloak_oidc_github_identity_provider" "g" {
  realm         = keycloak_realm.r.id
  client_id     = "c"
  client_secret = "s"
}
`
	pair := func(resource, first, second string) {
		for i, settings := range []string{first, second} {
			depends := ""
			if i == 1 {
				depends = fmt.Sprintf("depends_on = [keycloak_%s.x0]", resource)
			}
			config += fmt.Sprintf("\nresource \"keycloak_%s\" \"x%d\" {\n  realm_id = keycloak_realm.r.id\n  %s\n  %s\n}\n", resource, i, settings, depends)
		}
	}
	scope, client := "client_scope_id = keycloak_openid_client_scope.s[0].id", "client_id = keycloak_openid_client.c[0].id"
	pair("generic_role_mapper", client+"\n  role_id = keycloak_role.o[0].id", scope+"\n  role_id = keycloak_role.o[1].id")
	pair("generic_client_role_mapper", client+"\n  role_id = keycloak_role.o[2].id", scope+"\n  role_id = keycloak_role.o[3].id")
	pair("openid_audience_resolve_protocol_mapper", scope+"\n  name = \"m0\"", client+"\n  name = \"m1\"")
	pair("openid_audience_protocol_mapper", client+"\n  name = \"a0\"\n  included_client_audience = keycloak_openid_client.c[0].client_id",
		scope+"\n  name = \"a1\"\n  included_client_audience = keycloak_openid_client.c[1].client_id")
	pair("openid_hardcoded_role_protocol_mapper", client+"\n  name = \"h0\"\n  role_id = keycloak_role.o[0].id",
		client+"\n  name = \"h1\"\n  role_id = keycloak_role.o[1].id")
	saml := "client_scope_id = keycloak_saml_client_scope.s.id\n  saml_attribute_name = \"b\"\n  saml_attribute_name_format = \"Basic\"\n  name = "
	pair("saml_user_attribute_protocol_mapper", saml+"\"u0\"\n  user_attribute = \"a\"", saml+"\"u1\"\n  user_attribute = \"b\"")
	pair("saml_user_property_protocol_mapper", saml+"\"p0\"\n  user_property = \"email\"", saml+"\"p1\"\n  user_property = \"username\"")
	roles := func(i int) string {
		return fmt.Sprintf("role_ids = [keycloak_role.o[%d].id, keycloak_role.o[%d].id]\n  exhaustive = false", i, i+2)
	}
	pair("user_roles", "user_id = keycloak_user.u[0].id\n  "+roles(0), "user_id = keycloak_user.u[1].id\n  "+roles(1))
	pair("group_roles", "group_id = keycloak_group.g[0].id\n  "+roles(0), "group_id = keycloak_group.g[1].id\n  "+roles(1))
	user := `username = "federated%[1]d"
  federated_identity {
    identity_provider = keycloak_oidc_%[2]s_identity_provider.g.alias
    user_id           = "id%[1]d"
    user_name         = "n%[1]d"
  }`
	pair("user", fmt.Sprintf(user, 0, "google"), fmt.Sprintf(user, 1, "github"))
	fcObjects(t, "", config)
}

// A new user with a temporary password and required actions: Keycloak adds an action by itself.
func TestAccFieldCheckUserWithPassword(t *testing.T) {
	fcObjects(t, "", `
resource "keycloak_user" "x" {
  realm_id         = keycloak_realm.r.id
  username         = "user"
  required_actions = ["VERIFY_EMAIL"]
  initial_password {
    value     = "password"
    temporary = true
  }
}
`)
}

const fcPolicies = `
resource "keycloak_openid_client_user_policy" "p" {
  count              = 2
  realm_id           = keycloak_realm.r.id
  resource_server_id = data.keycloak_openid_client.permissions.id
  name               = "p${count.index}"
  decision_strategy  = "UNANIMOUS"
  logic              = "POSITIVE"
  users              = [keycloak_user.u[count.index].id]
  %s
}
`

func TestAccFieldCheckPermissionsV1(t *testing.T) {
	skipIfFGAPv2Enabled(testCtx, t, keycloakClient)
	config := fcAuthorizationClients + `
data "keycloak_openid_client" "permissions" {
  realm_id  = keycloak_realm.r.id
  client_id = "realm-management"
}

data "keycloak_openid_client" "account" {
  realm_id  = keycloak_realm.r.id
  client_id = "account"
}

# enables the authorization services of realm-management
resource "keycloak_openid_client_permissions" "account" {
  realm_id  = keycloak_realm.r.id
  client_id = data.keycloak_openid_client.account.id
}
` + fmt.Sprintf(fcPolicies, "depends_on = [keycloak_openid_client_permissions.account]")
	for _, x := range []struct {
		resource, settings string
		scopes             []string
	}{
		{"openid_client", "client_id = keycloak_openid_client.c[1].id", []string{"view", "manage", "configure", "map_roles", "map_roles_client_scope", "map_roles_composite", "token_exchange"}},
		{"group", "group_id = keycloak_group.g[1].id", []string{"view", "manage", "view_members", "manage_members", "manage_membership"}},
		{"users", "", []string{"view", "manage", "map_roles", "manage_group_membership", "impersonate", "user_impersonated"}},
	} {
		config += fmt.Sprintf("\nresource \"keycloak_%s_permissions\" \"x\" {\n  realm_id = keycloak_realm.r.id\n  %s\n", x.resource, x.settings)
		for _, s := range x.scopes {
			config += "  " + s + "_scope {\n    policies          = keycloak_openid_client_user_policy.p[*].id\n    description       = \"text\"\n    decision_strategy = \"CONSENSUS\"\n  }\n"
		}
		config += "}\n"
	}
	fcObjects(t, "", config)
}

func TestAccFieldCheckGroupAdminPermissions(t *testing.T) {
	skipIfFGAPv2NotEnabled(testCtx, t, keycloakClient)
	fcObjects(t, "  admin_permissions_enabled = true", fcAuthorizationClients+`
data "keycloak_openid_client" "permissions" {
  realm_id  = keycloak_realm.r.id
  client_id = "admin-permissions"
}

resource "keycloak_group_admin_permissions" "x" {
  realm_id          = keycloak_realm.r.id
  name              = "x"
  group_ids         = keycloak_group.g[*].id
  scopes            = ["view", "manage"]
  policies          = keycloak_openid_client_user_policy.p[*].id
  description       = "text"
  decision_strategy = "UNANIMOUS"
}
`+fmt.Sprintf(fcPolicies, ""))
}

// fcExtraFields has fields that are also checked on an object with certain other settings, because their bugs need them.
var fcExtraFields = map[string]struct {
	resource string
	fields   []string
}{
	"TestAccFieldCheckExtraClientWithRootUrl":       {"keycloak_openid_client", []string{"description", "web_origins"}},
	"TestAccFieldCheckExtraClientWithAuthorization": {"keycloak_openid_client", []string{"authorization"}},
	"TestAccFieldCheckExtraSamlClientCertificates":  {"keycloak_saml_client", []string{"signing_certificate", "encryption_certificate", "signing_private_key"}},
}

// A client with a root URL that doesn't need redirect URIs: Keycloak adds some by itself.
func TestAccFieldCheckExtraClientWithRootUrl(t *testing.T) {
	fcObjects(t, "", `
resource "keycloak_openid_client" "x" {
  count                        = 2
  realm_id                     = keycloak_realm.r.id
  client_id                    = "c${count.index}"
  access_type                  = "PUBLIC"
  direct_access_grants_enabled = true
  root_url                     = "https://example.com"
  web_origins                  = ["https://other${count.index}.example"]
  description                  = "text ${count.index}"
}
`)
}

// A client that gets authorization later.
func TestAccFieldCheckExtraClientWithAuthorization(t *testing.T) {
	fcObjects(t, "", `
resource "keycloak_openid_client" "first" {
  realm_id                 = keycloak_realm.r.id
  client_id                = "c0"
  access_type              = "CONFIDENTIAL"
  service_accounts_enabled = true
  authorization {
    policy_enforcement_mode = "ENFORCING"
  }
}

resource "keycloak_openid_client" "second" {
  realm_id                 = keycloak_realm.r.id
  client_id                = "c1"
  access_type              = "CONFIDENTIAL"
  service_accounts_enabled = true
  depends_on               = [keycloak_openid_client.first]
}
`)
}

// Keycloak returns the SHA1 of certificates and keys, but only if they are valid.
func TestAccFieldCheckExtraSamlClientCertificates(t *testing.T) {
	fcObjects(t, "", `
resource "keycloak_saml_client" "first" {
  realm_id               = keycloak_realm.r.id
  client_id              = "c0"
  signing_certificate    = file("testdata/saml-cert.pem")
  encryption_certificate = file("testdata/saml-cert.pem")
  signing_private_key    = file("testdata/saml-key.pem")
}

resource "keycloak_saml_client" "second" {
  realm_id                = keycloak_realm.r.id
  client_id               = "c1"
  sign_documents          = false
  sign_assertions         = false
  client_signature_required = false
  depends_on              = [keycloak_saml_client.first]
}
`)
}
