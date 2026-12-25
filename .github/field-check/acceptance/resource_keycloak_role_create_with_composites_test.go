package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccKeycloakRole_composites adds composite roles to an existing role. This one creates a role that already has them.
func TestAccKeycloakRole_createWithComposites(t *testing.T) {
	t.Parallel()

	prefix := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_role.composite"

	config := func(composites string) string {
		return fmt.Sprintf(`
data "keycloak_realm" "realm" {
	realm = "%[1]s"
}

resource "keycloak_role" "role" {
	count = 3

	realm_id = data.keycloak_realm.realm.id
	name     = "%[2]s-${count.index}"
}

resource "keycloak_role" "composite" {
	realm_id        = data.keycloak_realm.realm.id
	name            = "%[2]s-composite"
	composite_roles = %[3]s
}
		`, testAccRealm.Realm, prefix, composites)
	}

	check := func(indexes ...int) resource.TestCheckFunc {
		checks := []resource.TestCheckFunc{resource.TestCheckResourceAttr(name, "composite_roles.#", fmt.Sprint(len(indexes)))}
		for _, i := range indexes {
			checks = append(checks, resource.TestCheckTypeSetElemAttrPair(name, "composite_roles.*", fmt.Sprintf("keycloak_role.role.%d", i), "id"))
		}
		return resource.ComposeTestCheckFunc(checks...)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakRoleDestroy(),
		Steps: []resource.TestStep{
			{
				Config: config("[keycloak_role.role[0].id, keycloak_role.role[1].id]"),
				Check:  check(0, 1),
			},
			{
				Config: config("[keycloak_role.role[1].id, keycloak_role.role[2].id]"),
				Check:  check(1, 2),
			},
			{
				ResourceName:        name,
				ImportState:         true,
				ImportStateVerify:   true,
				ImportStateIdPrefix: testAccRealm.Realm + "/",
			},
		},
	})
}
