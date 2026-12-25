package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccKeycloakUser_changeFederatedIdentity(t *testing.T) {
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_user.user"

	config := func(index int) string {
		return fmt.Sprintf(`
resource "keycloak_realm" "realm" {
	realm = "%[1]s"
}

resource "keycloak_oidc_google_identity_provider" "idp" {
	count = 2

	realm         = keycloak_realm.realm.id
	alias         = "idp-${count.index}"
	client_id     = "id"
	client_secret = "secret"
}

resource "keycloak_user" "user" {
	realm_id = keycloak_realm.realm.id
	username = "user"

	federated_identity {
		identity_provider = keycloak_oidc_google_identity_provider.idp[%[2]d].alias
		user_id           = "id-%[2]d"
		user_name         = "name-%[2]d"
	}
}
		`, realm, index)
	}

	check := func(index int) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			user, err := keycloakClient.GetUser(testCtx, realm, s.RootModule().Resources[name].Primary.ID)
			if err != nil {
				return err
			}
			if n := len(user.FederatedIdentities); n != 1 {
				return fmt.Errorf("expected one federated identity, got %d", n)
			}
			i := user.FederatedIdentities[0]
			if i.IdentityProvider != fmt.Sprintf("idp-%d", index) || i.UserId != fmt.Sprintf("id-%d", index) || i.UserName != fmt.Sprintf("name-%d", index) {
				return fmt.Errorf("expected the federated identity with index %d, got %+v", index, i)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakUserDestroy(),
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

// Keycloak adds UPDATE_PASSWORD by itself if the password is temporary.
func TestAccKeycloakUser_requiredActionsWithTemporaryPassword(t *testing.T) {
	t.Parallel()

	username := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_user.user"

	config := func(requiredActions string) string {
		return fmt.Sprintf(`
data "keycloak_realm" "realm" {
	realm = "%s"
}

resource "keycloak_user" "user" {
	realm_id         = data.keycloak_realm.realm.id
	username         = "%s"
	required_actions = %s

	initial_password {
		value     = "password"
		temporary = true
	}
}
		`, testAccRealm.Realm, username, requiredActions)
	}

	check := func(requiredActions ...string) resource.TestCheckFunc {
		checks := []resource.TestCheckFunc{resource.TestCheckResourceAttr(name, "required_actions.#", fmt.Sprint(len(requiredActions)))}
		for _, x := range requiredActions {
			checks = append(checks, resource.TestCheckTypeSetElemAttr(name, "required_actions.*", x))
		}
		return resource.ComposeTestCheckFunc(checks...)
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakUserDestroy(),
		Steps: []resource.TestStep{
			{
				Config: config(`["UPDATE_PASSWORD"]`),
				Check:  check("UPDATE_PASSWORD"),
			},
			{
				Config: config(`["UPDATE_PASSWORD", "VERIFY_EMAIL"]`),
				Check:  check("UPDATE_PASSWORD", "VERIFY_EMAIL"),
			},
		},
	})
}
