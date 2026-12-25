package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestAccKeycloakOpenIdAudienceProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_audience_protocol_mapper",
		"included_client_audience = keycloak_openid_client.client[%d].client_id", testAccKeycloakOpenIdAudienceProtocolMapperDestroy())
}

func TestAccKeycloakOpenIdFullNameProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_full_name_protocol_mapper",
		"# mapper %d", testAccKeycloakOpenIdFullNameProtocolMapperDestroy())
}

func TestAccKeycloakOpenIdGroupMembershipProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_group_membership_protocol_mapper",
		`claim_name = "claim-%d"`, testAccKeycloakOpenIdGroupMembershipProtocolMapperDestroy())
}

func TestAccKeycloakOpenIdHardcodedRoleProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_hardcoded_role_protocol_mapper",
		"role_id = keycloak_role.role[%d].id", testAccKeycloakOpenIdHardcodedRoleProtocolMapperDestroy())
}

func TestAccKeycloakOpenIdSubProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_sub_protocol_mapper",
		"# mapper %d", testAccKeycloakOpenIdSubProtocolMapperDestroy())
}

func TestAccKeycloakOpenIdUserClientRoleProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "openid", "keycloak_openid_user_client_role_protocol_mapper",
		`claim_name = "claim-%d"`, testAccKeycloakOpenIdUserClientRoleProtocolMapperDestroy())
}

func TestAccKeycloakSamlUserAttributeProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "saml", "keycloak_saml_user_attribute_protocol_mapper", `
	user_attribute             = "user-attribute-%[1]d"
	saml_attribute_name        = "saml-attribute-%[1]d"
	saml_attribute_name_format = "Basic"`, testAccKeycloakSamlUserAttributeProtocolMapperDestroy())
}

func TestAccKeycloakSamlUserPropertyProtocolMapper_changeClientScope(t *testing.T) {
	testAccKeycloakProtocolMapperChangeClientScope(t, "saml", "keycloak_saml_user_property_protocol_mapper", `
	user_property              = "property%[1]d"
	saml_attribute_name        = "saml-attribute-%[1]d"
	saml_attribute_name_format = "Basic"`, testAccKeycloakSamlUserPropertyProtocolMapperDestroy())
}

// testAccKeycloakProtocolMapperChangeClientScope moves a protocol mapper to another client scope. The number in settings is the index of the
// client scope, and of the client or role that the mapper refers to.
func testAccKeycloakProtocolMapperChangeClientScope(t *testing.T, protocol, resourceType, settings string, destroy resource.TestCheckFunc) {
	t.Parallel()

	realm := acctest.RandomWithPrefix("tf-acc")
	name := resourceType + ".mapper"

	config := func(index int) string {
		return fmt.Sprintf(`
resource "keycloak_realm" "realm" {
	realm = "%[1]s"
}

resource "keycloak_%[2]s_client_scope" "scope" {
	count = 2

	realm_id = keycloak_realm.realm.id
	name     = "scope-${count.index}"
}

resource "keycloak_openid_client" "client" {
	count = 2

	realm_id    = keycloak_realm.realm.id
	client_id   = "client-${count.index}"
	access_type = "BEARER-ONLY"
}

resource "keycloak_role" "role" {
	count = 2

	realm_id = keycloak_realm.realm.id
	name     = "role-${count.index}"
}

resource "%[3]s" "mapper" {
	realm_id        = keycloak_realm.realm.id
	client_scope_id = keycloak_%[2]s_client_scope.scope[%[4]d].id
	name            = "mapper"
	%[5]s
}
		`, realm, protocol, resourceType, index, fmt.Sprintf(settings, index))
	}

	check := func(index int) resource.TestCheckFunc {
		return resource.TestCheckResourceAttrPair(name, "client_scope_id", fmt.Sprintf("keycloak_%s_client_scope.scope.%d", protocol, index), "id")
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             destroy,
		Steps: []resource.TestStep{
			{
				Config: config(0),
				Check:  check(0),
			},
			{
				Config: config(1),
				Check:  check(1),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: getGenericProtocolMapperIdForClientScope(name),
			},
		},
	})
}
