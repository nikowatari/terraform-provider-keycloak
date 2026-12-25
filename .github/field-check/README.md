# Field check

A nightly check that finds fields of the provider that don't do what the configuration and the plan say, for example a value that can't be emptied, or a change that shows up in every plan.

It changes every field of every resource on a real Keycloak, and compares the configuration, the plan, what Keycloak has after the apply, and the next plan. The result is the summary of the workflow run [field-check](../workflows/field-check.yml).

## How it finds the resources and fields

There is no list of resources or fields to maintain. The check hooks into the acceptance tests of the provider:

1. **Record:** all acceptance tests run once. The check writes down the configuration of every object that they create.
2. **Check:** for each resource, it runs a few of these tests again. When a test has created an object, the check changes the fields of that object one by one, and then puts the object back.
3. **Report:** the results of all shards become one summary.

So a new field is checked as soon as the provider has it, and a new resource as soon as it has an acceptance test. The values come from the tests, from the list of allowed values in the schema, or are made up. Fields that couldn't be checked are listed at the end of the summary.

The summary starts with what is new or gone. An issue is new if none of the last 30 nightly runs had it, and gone if it is missing three times in a row. The reason is that some results depend on the random names and values of the tests.

## What it does with each field

- **Set, change, empty and remove it.** For lists and maps also single elements and keys.
- **The same with values that are known only after the apply**, such as an attribute of another resource that changes in the same apply.
- **Create and import the object** with a value, with an empty one, and without the field.
- **Change it while it is in `ignore_changes`**, together with another field.
- **Repeat the most important changes on an object that has almost no other settings.** There it also goes through all allowed values.
- **Create the object with almost all settings at once.**
- **Import an object with almost no settings in the configuration, and change it.** The other settings in Keycloak have to stay.
- **Change an object that another one refers to**, if a value of the other one depends on it. For example, the path of a group contains the name of its parent.
- **Check a few objects with certain settings**, for bugs that only happen with them. They are listed in `fcExtraFields`.

## What it can't find

- **Bugs that need a certain combination of settings**, if it is neither the one of a test, nor "almost none" or "almost all". If such a bug is known, an object for it can be added to `objects_test.go`, with a name that starts with `TestAccFieldCheckExtra`.
- **A wrong default**, or a value that Keycloak stores but doesn't use.
- **Most bugs with several objects**, such as steps that get lost when their flow is replaced. The cause, that the flow is replaced in every apply, is found.
- **Problems of other Keycloak versions.** It runs with one version. Another one can be selected when the workflow is started by hand.

## Files

| File | Content |
|---|---|
| `server_test.go` | Hook into the provider, recording |
| `object_test.go` | Validate, plan, apply and read one object, like Terraform does |
| `check_test.go` | The changes |
| `references_test.go` | The changes of objects that others refer to |
| `values_test.go` | Helpers for values and schemas |
| `objects_test.go` | More objects, for fields and references that no acceptance test covers |
| `select.py` | Distributes the work over the shards |
| `report.py` | Decides what is an issue, and writes the summary |
| `accepted.json` | Findings that were looked at and are no issue, with the reason |
| `run.sh` | The steps of the workflow |

The files `*_test.go` are copied into the `provider` package before the tests are compiled. They aren't part of the normal tests.

## If a finding is no issue

Add it to `accepted.json`. `fields` is a regular expression for `<resource>.<field>`, and `kinds` are the names in `KINDS` of `report.py`. With `actions`, the rule only covers some of the changes, such as `clear|create-empty`. With `origins`, it only covers values that come from there, such as `other test`. It is then listed at the end of the summary with its reason.

## Check another branch

Start the workflow by hand, and enter the repository and the branch, tag or commit.
