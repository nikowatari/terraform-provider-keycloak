# Field check

A nightly check that finds fields of the provider that don't do what the configuration and the plan say, for example a value that can't be emptied, or a change that shows up in every plan.

It changes every field of every resource on a real Keycloak, and compares the configuration, the plan, what Keycloak has after the apply, and the next plan. The result is the summary of the workflow run [field-check](../workflows/field-check.yml).

## How it finds the resources and fields

There is no list of resources or fields to maintain. The check hooks into the acceptance tests of the provider:

1. **Record:** all acceptance tests run once. The check writes down the configuration of every object that they create.
2. **Check:** for each resource, it runs a few of these tests again. When a test has created an object, the check changes the fields of that object one by one, and then puts the object back.
3. **Reproduce:** every finding becomes a complete example that is run with real Terraform, see below.
4. **Report:** the results of all shards become one summary.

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
- **Create an object with only this field and what is required, and then change something else.** That has to work as well.
- **Try a change again with a new object if it fails.** If that works, the change should have worked, too.

## What it can't find

- **Bugs that need a certain combination of settings**, if it is neither the one of a test, nor "almost none" or "almost all".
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
| `acceptance/` | Acceptance tests that the provider doesn't have yet, see below |
| `configs_test.go` | Writes the complete configurations for the examples |
| `reproduce.py` | Makes an example for each finding, and runs it with real Terraform |
| `texts.py` | The texts of the issues |
| `issues.py` | Creates, reopens and closes issues for the findings, see below |
| `shards.py` | Distributes the work over the shards |
| `report.py` | Decides what is an issue, and writes the summary |
| `accepted.json` | Findings that were looked at and are no issue, with the reason |
| `run.sh` | The steps of the workflow |

The files `*_test.go` are copied into the `provider` package before the tests are compiled. They aren't part of the normal tests.

## Acceptance tests

The check can only change objects that an acceptance test creates. If no test covers a field, or a reference to another object, the right fix is an acceptance test for it. The folder `acceptance` has the ones that the provider doesn't have yet. They are normal tests that don't know anything about the check, and pass without it. They can be moved to the `provider` folder of the provider as they are. If it has a file with the same name, that one is used.

## Examples

The check talks to the provider directly, without Terraform. Before a finding becomes an issue, `reproduce.py` makes a complete Terraform configuration for it and runs it, like a reader of the issue would do: apply, change something, apply again, and plan. It uses the values that the check has used. Only IDs are replaced by references to the other resources of the example, because Keycloak creates new ones every time.

Each finding has a few candidates, the simplest one first. If one shows the problem, all settings that don't matter for it are removed. If none does, there is no issue. The examples run on a normal Keycloak if possible, and otherwise with the preview features or the old permissions. The issue says which features it needs.

## Issues

Set `CREATE_ISSUES` to `true` at the top of [the workflow](../workflows/field-check.yml), and allow issues in the settings of the repository. Then the nightly run creates an issue for every finding that has none, and the summary links them. As long as it is `false`, nothing is created, and the summary ends with a preview: all issues and comments exactly as they would be made.

- If a finding is found again after its issue was closed, the issue is reopened, with a comment that says what was found. The text of the issue gets the versions of this run (Keycloak, Terraform, and the commit of the provider), and its example and output. If somebody has edited the title or the text, only the versions in the text change, and the new example is in the comment.
- If none of the findings of an issue was found in three runs in a row, although their fields were checked, the issue is closed, with a comment. The same happens if `accepted.json` says that it is expected behavior.
- An issue has the sections of [Keycloak's template for bug reports](https://github.com/keycloak/.github/blob/main/.github/ISSUE_TEMPLATE/bug.yml). The steps and the output come from the example.
- Findings of the same kind, with the same kind of change and the same error, go into the same issue if they share a field or a resource. They usually have the same cause.
- Each issue contains a hidden list of its findings. A finding that is in the list of any issue with the label `field-check`, open or closed, doesn't get a new one. So the title and the text can be changed, but not the hidden list.
- The less important kinds of findings don't get issues, and neither do runs for another branch or repository.

## If a finding is no issue

Add it to `accepted.json`. Every rule there says why the finding is hidden:

- `"why": "expected behavior"`: the provider does the right thing. `reason` explains why.
- `"why": "known bug"`: only if there's a good reason to hide a bug from the summary. The rule also needs the URL of its `issue`. Delete it when the bug is fixed.

`fields` is a regular expression for `<resource>.<field>`, and `kinds` are the names in `KINDS` of `report.py`. With `actions`, the rule only covers some of the changes, such as `clear|create-empty`. With `origins`, it only covers values that come from there, such as `other test`. With `bases`, it only covers objects with the settings of a `test`, or with `few` or `all` settings. It is then listed at the end of the summary with its reason. Rules that don't match anything any more are named in the log of the report.

## Check another branch

Start the workflow by hand, and enter the repository and the branch, tag or commit.
