package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestAccKeycloakUserRoles_changeUser(t *testing.T) {
	t.Parallel()

	prefix := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_user_roles.user_roles"

	config := func(index int) string {
		return fmt.Sprintf(`
data "keycloak_realm" "realm" {
	realm = "%[1]s"
}

resource "keycloak_role" "role" {
	count = 2

	realm_id = data.keycloak_realm.realm.id
	name     = "%[2]s-${count.index}"
}

resource "keycloak_user" "user" {
	count = 2

	realm_id = data.keycloak_realm.realm.id
	username = "%[2]s-${count.index}"
}

resource "keycloak_user_roles" "user_roles" {
	realm_id   = data.keycloak_realm.realm.id
	user_id    = keycloak_user.user[%[3]d].id
	role_ids   = [keycloak_role.role[%[3]d].id]
	exhaustive = false
}
		`, testAccRealm.Realm, prefix, index)
	}

	check := func(index int) resource.TestCheckFunc {
		return resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttrPair(name, "user_id", fmt.Sprintf("keycloak_user.user.%d", index), "id"),
			testAccCheckKeycloakUserHasRoles(name, false),
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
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
