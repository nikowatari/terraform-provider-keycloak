package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccKeycloakSamlClient_changeCertificates(t *testing.T) {
	t.Parallel()

	clientId := acctest.RandomWithPrefix("tf-acc")
	name := "keycloak_saml_client.saml_client"
	before := ""

	config := func(certificate string) string {
		return fmt.Sprintf(`
data "keycloak_realm" "realm" {
	realm = "%[1]s"
}

resource "keycloak_saml_client" "saml_client" {
	realm_id               = data.keycloak_realm.realm.id
	client_id              = "%[2]s"
	signing_certificate    = file("%[3]s")
	encryption_certificate = file("%[3]s")
}
		`, testAccRealm.Realm, clientId, certificate)
	}

	// Keycloak calculates the SHA1 of both certificates
	check := func(s *terraform.State) error {
		attributes := s.RootModule().Resources[name].Primary.Attributes
		signing, encryption := attributes["signing_certificate_sha1"], attributes["encryption_certificate_sha1"]
		if signing == "" || signing != encryption || signing == before {
			return fmt.Errorf("expected a new SHA1 for both certificates, got %q and %q, before it was %q", signing, encryption, before)
		}
		before = signing
		return nil
	}

	resource.Test(t, resource.TestCase{
		ProtoV5ProviderFactories: testAccProtoV5ProviderFactories,
		PreCheck:                 func() { testAccPreCheck(t) },
		CheckDestroy:             testAccCheckKeycloakSamlClientDestroy(),
		Steps: []resource.TestStep{
			{
				Config: config("testdata/saml-cert.pem"),
				Check:  check,
			},
			{
				Config: config("testdata/tls/server-cert.pem"),
				Check:  check,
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
