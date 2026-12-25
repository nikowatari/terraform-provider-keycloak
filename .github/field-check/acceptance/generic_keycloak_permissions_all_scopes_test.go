package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestAccKeycloakGroupPermission_allScopes(t *testing.T) {
	testAccKeycloakPermissionsAllScopes(t, "keycloak_group_permissions", "group_id = keycloak_group.group.id",
		"view", "manage", "view_members", "manage_members", "manage_membership")
}

func TestAccKeycloakOpenidClientPermission_allScopes(t *testing.T) {
	testAccKeycloakPermissionsAllScopes(t, "keycloak_openid_client_permissions", "client_id = keycloak_openid_client.client.id",
		"view", "manage", "configure", "map_roles", "map_roles_client_scope", "map_roles_composite", "token_exchange")
}

func TestAccKeycloakUsersPermission_allScopes(t *testing.T) {
	testAccKeycloakPermissionsAllScopes(t, "keycloak_users_permissions", "",
		"view", "manage", "map_roles", "manage_group_membership", "impersonate", "user_impersonated")
}

// testAccKeycloakPermissionsAllScopes configures all scopes of a permission resource, and then changes the policy and all other settings of each.
func testAccKeycloakPermissionsAllScopes(t *testing.T, resourceType, object string, scopes ...string) {
	skipIfFGAPv2Enabled(testCtx, t, keycloakClient)
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := resourceType + ".permissions"

	config := func(index int, decisionStrategy string) string {
		blocks := strings.Builder{}
		for _, scope := range scopes {
			fmt.Fprintf(&blocks, `
	%[1]s_scope {
		policies          = [keycloak_openid_client_user_policy.policy[%[2]d].id]
		description       = "%[1]s %[2]d"
		decision_strategy = "%[3]s"
	}
`, scope, index, decisionStrategy)
		}
		return fmt.Sprintf(`
resource "keycloak_realm" "realm" {
	realm = "%s"
}

resource "keycloak_group" "group" {
	realm_id = keycloak_realm.realm.id
	name     = "group"
}

resource "keycloak_openid_client" "client" {
	realm_id    = keycloak_realm.realm.id
	client_id   = "client"
	access_type = "BEARER-ONLY"
}

resource "keycloak_user" "user" {
	count = 2

	realm_id = keycloak_realm.realm.id
	username = "user-${count.index}"
}

data "keycloak_openid_client" "account" {
	realm_id  = keycloak_realm.realm.id
	client_id = "account"
}

data "keycloak_openid_client" "realm_management" {
	realm_id  = keycloak_realm.realm.id
	client_id = "realm-management"
}

# enables the authorization services of realm-management
resource "keycloak_openid_client_permissions" "account" {
	realm_id  = keycloak_realm.realm.id
	client_id = data.keycloak_openid_client.account.id
}

resource "keycloak_openid_client_user_policy" "policy" {
	count = 2

	realm_id           = keycloak_realm.realm.id
	resource_server_id = data.keycloak_openid_client.realm_management.id
	name               = "policy-${count.index}"
	logic              = "POSITIVE"
	decision_strategy  = "UNANIMOUS"
	users              = [keycloak_user.user[count.index].id]

	depends_on = [keycloak_openid_client_permissions.account]
}

resource "%s" "permissions" {
	realm_id = keycloak_realm.realm.id
	%s
	%s
}
		`, realm, resourceType, object, blocks.String())
	}

	check := func(index int, decisionStrategy string) resource.TestCheckFunc {
		var checks []resource.TestCheckFunc
		for _, scope := range scopes {
			block := scope + "_scope.0."
			checks = append(checks,
				resource.TestCheckResourceAttr(name, block+"policies.#", "1"),
				resource.TestCheckTypeSetElemAttrPair(name, block+"policies.*", fmt.Sprintf("keycloak_openid_client_user_policy.policy.%d", index), "id"),
				resource.TestCheckResourceAttr(name, block+"description", fmt.Sprintf("%s %d", scope, index)),
				resource.TestCheckResourceAttr(name, block+"decision_strategy", decisionStrategy),
			)
		}
		return resource.ComposeTestCheckFunc(checks...)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				Config: config(0, "UNANIMOUS"),
				Check:  check(0, "UNANIMOUS"),
			},
			{
				Config: config(1, "CONSENSUS"),
				Check:  check(1, "CONSENSUS"),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}
