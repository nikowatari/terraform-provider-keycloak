package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccKeycloakOpenidClientAggregatePolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_aggregate_policy", `
	policies = [keycloak_openid_client_user_policy.other[%d].id]`)
}

func TestAccKeycloakOpenidClientAuthorizationClientScopePolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_authorization_client_scope_policy", `
	scope {
		id       = keycloak_openid_client_scope.scope[%d].id
		required = true
	}`)
}

func TestAccKeycloakOpenidClientClientPolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_client_policy", `
	clients = [keycloak_openid_client.client[%d].id]`)
}

func TestAccKeycloakOpenidClientGroupPolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_group_policy", `
	groups_claim = "groups-%[1]d"
	groups {
		id              = keycloak_group.group[%[1]d].id
		path            = keycloak_group.group[%[1]d].path
		extend_children = true
	}`)
}

func TestAccKeycloakOpenidClientRegexPolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_regex_policy", `
	target_claim = "claim-%[1]d"
	pattern      = "pattern-%[1]d"`)
}

func TestAccKeycloakOpenidClientRolePolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_role_policy", `
	type = "role"
	role {
		id       = keycloak_role.role[%d].id
		required = true
	}`)
}

func TestAccKeycloakOpenidClientTimePolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_time_policy", `
	not_before      = "203%[1]d-01-01 00:00:00"
	not_on_or_after = "203%[1]d-12-31 00:00:00"
	day_month       = "1%[1]d"
	day_month_end   = "2%[1]d"
	month           = "1%[1]d"
	month_end       = "12"
	year            = "203%[1]d"
	year_end        = "204%[1]d"
	hour            = "1%[1]d"
	hour_end        = "2%[1]d"
	minute          = "1%[1]d"
	minute_end      = "2%[1]d"`)
}

func TestAccKeycloakOpenidClientUserPolicy_update(t *testing.T) {
	testAccKeycloakOpenidClientPolicyUpdate(t, "keycloak_openid_client_user_policy", `
	users = [keycloak_user.user[%d].id]`)
}

// testAccKeycloakOpenidClientPolicyUpdate creates a policy with a description, and then changes everything but its client. The number in
// settings is the index of the user, role or other object that the policy refers to.
func testAccKeycloakOpenidClientPolicyUpdate(t *testing.T, resourceType, settings string) {
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := resourceType + ".policy"

	config := func(index int, logic, decisionStrategy string) string {
		return testKeycloakOpenidClientAuthorization_objects(realm) + fmt.Sprintf(`
resource "%[1]s" "policy" {
	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "policy-%[2]d"
	description        = "Description %[2]d"
	logic              = "%[3]s"
	decision_strategy  = "%[4]s"
	%[5]s
}
		`, resourceType, index, logic, decisionStrategy, fmt.Sprintf(settings, index))
	}

	check := func(index int, logic, decisionStrategy string) resource.TestCheckFunc {
		return resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttr(name, "name", fmt.Sprintf("policy-%d", index)),
			resource.TestCheckResourceAttr(name, "description", fmt.Sprintf("Description %d", index)),
			resource.TestCheckResourceAttr(name, "logic", logic),
			resource.TestCheckResourceAttr(name, "decision_strategy", decisionStrategy),
			func(s *terraform.State) error {
				rs := s.RootModule().Resources[name].Primary
				policy, err := keycloakClient.GetClientAuthorizationPolicyByName(testCtx, realm, rs.Attributes["resource_server_id"], fmt.Sprintf("policy-%d", index))
				if err != nil {
					return err
				}
				if policy.Id != rs.ID || policy.Logic != logic || policy.DecisionStrategy != decisionStrategy {
					return fmt.Errorf("expected policy %s with logic %s and decision strategy %s, got %+v", rs.ID, logic, decisionStrategy, policy)
				}
				return nil
			},
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: config(1, "NEGATIVE", "UNANIMOUS"),
				Check:  check(1, "NEGATIVE", "UNANIMOUS"),
			},
			{
				Config: config(0, "POSITIVE", "AFFIRMATIVE"),
				Check:  check(0, "POSITIVE", "AFFIRMATIVE"),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: getResourceKeycloakGenericClientAuthorizationPolicyImportId(name),
			},
		},
	})
}

func TestAccKeycloakOpenidClientAuthorizationPermission_updateScopePermission(t *testing.T) {
	testAccKeycloakOpenidClientAuthorizationPermissionUpdate(t, "scope", "scopes", "keycloak_openid_client_authorization_scope.scope")
}

func TestAccKeycloakOpenidClientAuthorizationPermission_updateResourcePermission(t *testing.T) {
	testAccKeycloakOpenidClientAuthorizationPermissionUpdate(t, "resource", "resources", "keycloak_openid_client_authorization_resource.resource")
}

// testAccKeycloakOpenidClientAuthorizationPermissionUpdate creates a permission with one policy and one scope or resource, and replaces them
// with other ones.
func testAccKeycloakOpenidClientAuthorizationPermissionUpdate(t *testing.T, permissionType, field, objects string) {
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_openid_client_authorization_permission.permission"

	config := func(index int, decisionStrategy string) string {
		return testKeycloakOpenidClientAuthorization_objects(realm) + fmt.Sprintf(`
resource "keycloak_openid_client_authorization_permission" "permission" {
	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "permission-%[1]d"
	description        = "Description %[1]d"
	type               = "%[2]s"
	decision_strategy  = "%[3]s"
	policies           = [keycloak_openid_client_user_policy.other[%[1]d].id]
	%[4]s              = [%[5]s[%[1]d].id]
}
		`, index, permissionType, decisionStrategy, field, objects)
	}

	check := func(index int, decisionStrategy string) resource.TestCheckFunc {
		return resource.ComposeTestCheckFunc(
			testAccCheckKeycloakOpenidClientAuthorizationPermissionExists(name),
			resource.TestCheckResourceAttr(name, "name", fmt.Sprintf("permission-%d", index)),
			resource.TestCheckResourceAttr(name, "description", fmt.Sprintf("Description %d", index)),
			resource.TestCheckResourceAttr(name, "type", permissionType),
			resource.TestCheckResourceAttr(name, "decision_strategy", decisionStrategy),
			resource.TestCheckResourceAttr(name, "policies.#", "1"),
			resource.TestCheckTypeSetElemAttrPair(name, "policies.*", fmt.Sprintf("keycloak_openid_client_user_policy.other.%d", index), "id"),
			resource.TestCheckResourceAttr(name, field+".#", "1"),
			resource.TestCheckTypeSetElemAttrPair(name, field+".*", fmt.Sprintf("%s.%d", objects, index), "id"),
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakOpenidClientAuthorizationPermissionDestroy(),
		Steps: []resource.TestStep{
			{
				Config: config(1, "CONSENSUS"),
				Check:  check(1, "CONSENSUS"),
			},
			{
				Config: config(0, "AFFIRMATIVE"),
				Check:  check(0, "AFFIRMATIVE"),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: getResourceKeycloakGenericClientAuthorizationPolicyImportId(name),
			},
		},
	})
}

func TestAccKeycloakOpenidClientAuthorizationResource_updateScopes(t *testing.T) {
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_openid_client_authorization_resource.with_scope"

	config := func(index int) string {
		return testKeycloakOpenidClientAuthorization_objects(realm) + fmt.Sprintf(`
resource "keycloak_openid_client_authorization_resource" "with_scope" {
	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "with-scope"
	scopes             = [keycloak_openid_client_authorization_scope.scope[%d].name]
}
		`, index)
	}

	check := func(index int) resource.TestCheckFunc {
		return resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttr(name, "scopes.#", "1"),
			resource.TestCheckTypeSetElemAttr(name, "scopes.*", fmt.Sprintf("scope-%d", index)),
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakOpenidClientAuthorizationResourceDestroy(),
		Steps: []resource.TestStep{
			{
				Config: config(0),
				Check:  check(0),
			},
			{
				Config: config(1),
				Check:  check(1),
			},
		},
	})
}

// testKeycloakOpenidClientAuthorization_objects returns two of everything that a policy or permission can refer to.
func testKeycloakOpenidClientAuthorization_objects(realm string) string {
	return fmt.Sprintf(`
resource "keycloak_realm" "realm" {
	realm = "%s"
}

resource "keycloak_openid_client" "client" {
	count = 2

	realm_id                 = keycloak_realm.realm.id
	client_id                = "client-${count.index}"
	access_type              = "CONFIDENTIAL"
	service_accounts_enabled = true

	authorization {
		policy_enforcement_mode = "ENFORCING"
	}
}

resource "keycloak_openid_client_scope" "scope" {
	count = 2

	realm_id = keycloak_realm.realm.id
	name     = "scope-${count.index}"
}

resource "keycloak_group" "group" {
	count = 2

	realm_id = keycloak_realm.realm.id
	name     = "group-${count.index}"
}

resource "keycloak_role" "role" {
	count = 2

	realm_id = keycloak_realm.realm.id
	name     = "role-${count.index}"
}

resource "keycloak_user" "user" {
	count = 2

	realm_id = keycloak_realm.realm.id
	username = "user-${count.index}"
}

resource "keycloak_openid_client_user_policy" "other" {
	count = 2

	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "other-${count.index}"
	logic              = "POSITIVE"
	decision_strategy  = "UNANIMOUS"
	users              = [keycloak_user.user[count.index].id]
}

resource "keycloak_openid_client_authorization_scope" "scope" {
	count = 2

	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "scope-${count.index}"
}

resource "keycloak_openid_client_authorization_resource" "resource" {
	count = 2

	realm_id           = keycloak_realm.realm.id
	resource_server_id = keycloak_openid_client.client[0].resource_server_id
	name               = "resource-${count.index}"
}
	`, realm)
}
