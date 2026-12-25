"""The text of an issue, with the sections of Keycloak's template for bug reports:
https://github.com/keycloak/.github/blob/main/.github/ISSUE_TEMPLATE/bug.yml

The example comes from reproduce.py, which has run it with real Terraform.
"""
import collections
import difflib
import json
import re

# What was done in the example, as the first half of a sentence. {f} is the field, {r} the resource, {k} another field that changes.
WHEN = {
    'set': 'If {f} of an existing {r} is set',
    'add': 'If {f} is added to an existing {r}',
    'change': 'If {f} of a {r} changes',
    'change-late': 'If {f} of a {r} changes to a value that is known only after the apply',
    'change-late-element': 'If {f} of a {r} changes, and one of the new values is known only after the apply',
    'clear': 'If {f} of a {r} is changed to an empty value',
    'clear-late': 'If {f} of a {r} changes to a value that is known only after the apply, and is empty',
    'remove': 'If {f} of a {r} is removed from the configuration',
    'remove-one': 'If one value is removed from {f} of a {r}',
    'set-late': 'If {f} of a {r} is set for the first time, to a value that is known only after the apply',
    'key-change': 'If the value of a key in {f} of a {r} changes',
    'key-change-late': 'If the value of a key in {f} of a {r} changes to one that is known only after the apply',
    'key-clear': 'If the value of a key in {f} of a {r} is changed to an empty text',
    'key-clear-late': 'If the value of a key in {f} of a {r} changes to one that is known only after the apply, and is empty',
    'key-remove': 'If a key is removed from {f} of a {r}',
    'key-add-empty': 'If a key with an empty value is added to {f} of a {r}',
    'key-set-late': 'If a key is added to {f} of a {r}, and its value is known only after the apply',
    'create': 'If a {r} is created with {f}',
    'create-empty': 'If a {r} is created with an empty value for {f}',
    'create-unset': 'If a {r} is created without {f}',
    'create-late': 'If a {r} is created, and the value of {f} is known only after the apply',
    'import': 'If an existing {r} is taken over with `import = true`, and {f} is configured',
    'import-empty': 'If an existing {r} is taken over with `import = true`, and the configured value of {f} is empty',
    'import-unset': 'If an existing {r} is taken over with `import = true`, and {f} isn\'t configured',
    'import-update': 'If an existing {r} is taken over with `import = true`, and then {k} changes',
    'ignore-change': 'If {f} of a {r} is in `ignore_changes`, and both {f} and another field change in the configuration',
    'ignore-clear': 'If {f} of a {r} is in `ignore_changes` and is changed to an empty value in the configuration, and another field changes',
    'ignore-remove': 'If {f} of a {r} is in `ignore_changes` and is removed from the configuration, and another field changes',
    'update': 'If a {r} was created with {f}, and {k} changes',
    'reference': 'If {k} changes in the other resource that a {r} refers to',
}

# What happens then, as the second half, and what should happen instead. {o} is the other field that changes too.
RESULT = {
    'crash': ('the provider crashes.', 'The apply succeeds, or fails with an error that says what is wrong.'),
    'inconsistent': ('the apply fails with "Provider produced inconsistent final plan".', 'The plan shows `(known after apply)` for {f}, and the apply succeeds.'),
    'server-error': ('the apply fails with an error of Keycloak.', None),
    'rejected': ('the apply fails, although the field is optional.', 'The apply succeeds, because {f} is optional. If it is required, the plan fails with an error that says so.'),
    'refused': ('the apply fails, although the same configuration works for a new object.',
                'The change works, as the same configuration does for a new {r}. If Keycloak can\'t change it, Terraform replaces the object.'),
    'fixed-value': ('the plan shows an update, but Keycloak can\'t change the value of an existing object.', 'Terraform replaces the {r}, because Keycloak can\'t change {f} of an existing one.'),
    'ignored': ('Terraform shows no change, and Keycloak keeps another value. There is no error or warning.', 'The plan shows the change, and the apply writes it.'),
    'ignored-late': ('the apply succeeds, but Keycloak keeps the old value. Only the next apply writes the new one.',
                     'The plan shows `(known after apply)` for {f}, and the apply writes the new value. The plan after it says "No changes".'),
    'other-changed': ('{o} also changes, but the plan doesn\'t show that. Everything that uses {o} keeps the old value until the next apply, or the apply fails.',
                      'The plan shows `(known after apply)` for {o}, and everything that uses it gets the new value in the same apply.'),
    'import-lost': ('settings that aren\'t in the configuration are removed from Keycloak.', 'Settings that aren\'t in the configuration stay as they are in Keycloak.'),
    'ignore-changes': ('the new value is written to Keycloak anyway.', '{f} keeps its old value in Keycloak, because it is in `ignore_changes`.'),
    'not-written': ('the apply succeeds, but Keycloak has another value. Every following plan shows the change again.',
                    'After the apply, Keycloak has the configured value, and the next plan says "No changes". If that isn\'t possible, the plan shows a replacement or an error.'),
    'every-plan': ('the apply works, but every following plan shows a change again.', 'The plan after the apply says "No changes".'),
    'import-ignored': ('the apply doesn\'t write it, and Keycloak keeps the old value.', 'The apply that takes over the {r} writes {f}, and the next plan says "No changes".'),
    'import-unset': ('the plan doesn\'t know that {f} has a value in Keycloak. Using it somewhere else doesn\'t work in the first apply.',
                     'The plan shows `(known after apply)` for {f}, and everything that uses it gets the value in the first apply.'),
}
TITLES = {
    'crash': 'the provider crashes',
    'inconsistent': 'the apply fails if a value is known only after the apply',
    'server-error': 'the apply fails with an error of Keycloak',
    'rejected': 'the apply fails without this optional field',
    'refused': 'a valid change fails',
    'fixed-value': 'a change is planned as an update, but needs a new object',
    'ignored': 'a change is ignored',
    'ignored-late': 'a value that is known only after the apply is ignored',
    'other-changed': 'the plan doesn\'t show that the value changes',
    'import-lost': 'settings get lost after an import',
    'ignore-changes': 'the value changes although it is in `ignore_changes`',
    'not-written': 'a change has no effect',
    'every-plan': 'shown as a change in every plan',
    'import-ignored': 'ignored when an object is imported',
    'import-unset': 'the plan of an import doesn\'t know the value',
}
EMPTY = ('clear', 'clear-late', 'key-clear', 'key-clear-late', 'key-add-empty', 'create-empty', 'import-empty')


def code(x):
    return f'`{x}`'


def show(v):
    """A value for a sentence, if it is short enough. The braces are for fill()."""
    text = 'empty' if v in (None, '', [], {}) else code(json.dumps(v, ensure_ascii=False))
    return text.replace('{', '{{').replace('}', '}}') if len(text) <= 80 else None


def fill(text, kind, resource, field, example):
    key = example.get('key') or ''
    other = kind == 'other-changed'
    return text.format(r=code(resource), f=code(example['field'] if other else field), o=code(field), k=code(key.split('.')[-1]) if key else 'another field')


def fence(language, text):
    ticks = '```'
    while ticks in text:
        ticks += '`'
    text = text.strip('\n')
    return f'{ticks}{language}\n{text}\n{ticks}'


def indent(text):
    return '\n'.join('   ' + x if x else '' for x in text.split('\n'))


def difference(old, new):
    """The changed lines, with a few lines around them. It doesn't matter if only the alignment of a line has changed."""
    old, new = old.strip().split('\n'), new.strip().split('\n')
    out = []
    m = difflib.SequenceMatcher(None, *([re.sub(r' +=', ' =', x) for x in lines] for lines in (old, new)), autojunk=False)
    for n, group in enumerate(m.get_grouped_opcodes(3)):
        out += [' ...'] if n else []
        for tag, a, b, c, d in group:
            out += [' ' + x for x in new[c:d]] if tag == 'equal' else ['-' + x for x in old[a:b]] + ['+' + x for x in new[c:d]]
    return '\n'.join(x.rstrip() for x in out)


def expected(kind, resource, field, example):
    text = RESULT[kind][1]
    if kind == 'server-error':
        if example['action'] in ('remove', 'create-unset'):
            text = 'The apply succeeds, because {f} is optional. If Keycloak needs it, the plan fails with an error that says so.'
        elif example['action'] in ('change', 'change-late', 'add'):
            text = 'The change works. If Keycloak can\'t do it, the plan shows a replacement, or fails with an error that says what is wrong.'
        else:
            text = 'The apply succeeds. If the configuration isn\'t valid, the plan fails with an error that says what is wrong.'
    if kind in ('ignored', 'import-ignored') and example['action'] in EMPTY:
        text += ' If the value can\'t be empty, the plan fails with an error that says so.'
    return fill(text, kind, resource, field, example)


def actual(kind, resource, field, example):
    value, old, output = show(example.get('value')), show(example.get('old')), example['output']
    changes = any(c['config'] for c in example['commands'][1:])
    if output.startswith('Error: '):
        text = 'The apply fails:'
    elif kind == 'ignored' or kind == 'import-ignored' and 'No changes.' in output:
        text = ('Terraform shows no change' if changes else 'The apply succeeds') + (f', but {{f}} is still {value} in Keycloak' if value and kind != 'ignored' or value and changes else
                                                                                      f', but {{f}} is {value} in Keycloak' if value else ', but Keycloak has another value') + ':'
    elif kind == 'ignored-late':
        text = 'The apply only changes `terraform_data.value`. The next plan shows that the change is missing in Keycloak:'
    elif kind == 'other-changed':
        text = 'The plan doesn\'t show that {o} changes. Only the next one updates `terraform_data.uses`, which uses the value:'
    elif kind == 'import-unset':
        text = 'The plan doesn\'t know the value of {f}. Only the next one updates `terraform_data.uses`, which uses it:'
    elif kind == 'import-lost':
        text = 'The apply after the import removes them:'
    elif kind == 'ignore-changes':
        text = f'The plan doesn\'t show a change of {{f}}' + (f', but it changes from {old} to {value}' if old and value else ', but it changes in Keycloak') + ':'
    else:
        text = 'The apply succeeds' + (f', but {{f}} is {value} in Keycloak' if value and kind != 'every-plan' else '') + '. The next plan shows the change again:'
    return fill(text, kind, resource, field, example) + '\n\n' + fence('', output)


def steps(resource, example, keycloak):
    """The numbered list of what a reader has to do."""
    features = f' --features={example["features"]}' if example.get('features') else ''
    out = ['Start Keycloak:\n\n' + fence('', 'docker run -p 8080:8080 -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin '
                                         f'quay.io/keycloak/keycloak:{keycloak} start-dev{features}')]
    config, failed = None, example['output'].startswith('Error: ')
    commands = example['commands'][:-1] if example.get('shown_by') == 'apply' and example['commands'][-1]['command'] == 'plan' else example['commands']
    for n, c in enumerate(commands, 1):
        result = '' if n < len(commands) else ' It fails with the error above.' if failed else ' It shows the output above.'
        if c['command'] == 'state rm':
            out.append(f'Run `terraform state rm {resource}.example`. Now the object exists in Keycloak, but Terraform doesn\'t know it, as if it was created by hand.')
        elif c['command'] == 'plan':
            out.append(f'Run `terraform plan`.{result}')
        elif config is None:
            config = c['config']
            out.append('Run `terraform init` and `terraform apply` with this configuration' + (f'.{result}' if result else ':') + '\n\n' + fence('hcl', config))
        else:
            out.append('Change the configuration, and run `terraform apply` again' + (f'.{result}' if result else ':') + '\n\n' + fence('diff', difference(config, c['config'])))
            config = c['config']
    return '\n\n'.join(f'{n}. ' + indent(x).lstrip() for n, x in enumerate(out, 1))


def best(findings, examples):
    """The finding of an issue that has the simplest example."""
    def size(key):
        e = examples[key]
        return bool(e.get('features')), max(len(c['config'] or '') for c in e['commands']), len(e['output']), key
    return min((k for k in findings if k in examples), key=size)


def body(findings, examples, table, version, keycloak, run):
    """The text of an issue for several findings of the same kind. table(findings) lists their fields."""
    key = best(findings, examples)
    kind, name = key.split(' ', 1)
    resource, field = name.split('.', 1)
    example = examples[key]
    problem = fill(f"{WHEN[example['action']]}, {RESULT[kind][0]}", kind, resource, field, example)
    if len(findings) > 1:
        problem += '\n\nThis affects:\n\n' + table(findings)
    return '\n\n'.join([
        '### Describe the bug', problem,
        '### Version', version,
        '### Expected behavior', expected(kind, resource, field, example),
        '### Actual behavior', actual(kind, resource, field, example),
        '### How to Reproduce?', steps(resource, example, keycloak),
        f'---\n\nFound and reproduced by the [field check]({run}).' if run else ''.strip()]).strip()


def update(text, version, keycloak, run):
    """Change only the versions in the text of an issue, and the link to the run."""
    text = re.sub(r'^(### Version)[ \t]*\n.*?(?=^#|^---|^<!--|\Z)', lambda m: f'{m.group(1)}\n\n{version}\n\n', text.replace('\r\n', '\n'),
                  count=1, flags=re.S | re.M)
    text = re.sub(r'(quay\.io/keycloak/keycloak:)[\w.-]+', lambda m: m.group(1) + keycloak, text)
    return re.sub(r'(reproduced by the \[field check\]\()[^)]*', lambda m: m.group(1) + run, text)


def again(findings, examples, version, keycloak, run, edited):
    """The comment for an issue that is opened again."""
    key = best(findings, examples)
    kind, name = key.split(' ', 1)
    resource, field = name.split('.', 1)
    names = collections.OrderedDict((k.split(' ', 1)[1], 1) for k in findings)
    out = [f"The [field check]({run}) found and reproduced this again, so the issue is open again: " + ', '.join(code(re.sub(r'\.\*$', '', x)) for x in names), version]
    if edited:
        out += ['The text of the issue was edited by hand, so only the versions in it were updated. This is the example of this run:',
                actual(kind, resource, field, examples[key]), steps(resource, examples[key], keycloak)]
    else:
        out += ['The text of the issue now has these versions, and the example and the output of this run.']
    return '\n\n'.join(out + ['If this is expected behavior, add a rule to `accepted.json`. Then the check closes the issue, and it stays closed.'])
