#!/usr/bin/env python3
"""Turn the results of the field check into a list of issues and a summary.

report.py --fields fields.jsonl --accepted accepted.json --results results.json --summary summary.md
          [--previous results.json] [--title text] [--about markdown] [--issues owner/repository] [--preview issues.md] [--run url]
          [--reproductions reproductions.json]... [--version text] [--keycloak version] <out.jsonl>...
report.py --fields fields.jsonl --accepted accepted.json --findings findings.json <out.jsonl>...
"""
import argparse
import collections
import datetime
import json
import re

import texts

EMPTY = {'null', 'none', '""', '0', 'false', '{}', '[]', ''}

# The kinds of issues, the worst first: name, explanation, and if it is hidden from the user of the provider.
KINDS = {
    'crash': ('The provider crashes', 'The provider panics during the plan or the apply.'),
    'inconsistent': ('The apply fails: inconsistent final plan',
                     'A value is known only during the apply. Terraform stops with "Provider produced inconsistent final plan", because the second plan differs from the first one.'),
    'server-error': ('The apply fails: error 500 or 404',
                     'The configuration is valid for the provider, but Keycloak answers a request with "500 Internal Server Error" or "404 Not Found".'),
    'rejected': ('The apply fails without an optional field', 'The provider says that the field is optional, but without it, Keycloak answers with "400 Bad Request".'),
    'fixed-value': ('A change needs a new object', 'The plan shows an update, but Keycloak answers that the value of an existing object can\'t be changed. Terraform should replace the object.'),
    'refused': ('A valid change fails', 'The plan or the apply fails, although the same configuration works for a new object. For example, the provider refuses it because of an old value, or it should replace the object.'),
    'ignored': ('A change is ignored', 'The configuration changes, but the plan shows no change. Keycloak keeps the old value.'),
    'ignored-late': ('A value that is known only after the apply is ignored',
                     'The value comes from another resource that changes in the same apply. The apply succeeds, but Keycloak keeps the old value until the next one.'),
    'other-changed': ('Another setting changes too', 'Something changes in Keycloak that the plan doesn\'t show.'),
    'import-lost': ('Settings get lost after an import',
                    'With `import = true`, the next change after the import also removes settings that aren\'t in the configuration.'),
    'ignore-changes': ('Written although it is in `ignore_changes`', 'The new value of an ignored field is written to Keycloak with the next change of another field.'),
    'not-written': ('A change has no effect', 'The plan shows the change and the apply succeeds, but Keycloak has another value. Every following plan shows the change again.'),
    'every-plan': ('Shown as a change in every plan', 'The apply works, but the next plan shows a change again.'),
    'import-ignored': ('Ignored when an object is imported', 'With `import = true`, the first apply doesn\'t write the value. The next plan shows it as a change.'),
    'import-unset': ('Not known in the plan of an import',
                     'With `import = true`, a field that isn\'t configured is planned as empty, but has a value afterwards. Using it in another resource makes the apply fail.'),
    'secret': ('A secret isn\'t sent', 'The version of a write-only field changes, but no request contains the new value.'),
    'rule': ('A change is refused by Keycloak', 'The configuration is valid for the provider, but Keycloak answers with "400 Bad Request". Often, this is a rule of Keycloak that the message explains.'),
    'kept': ('Keeps its value when it is removed from the configuration',
             'The plan shows no change, and Keycloak keeps the value. This can be intended, but then the documentation should say so.'),
    'not-read': ('Changes in Keycloak aren\'t noticed', 'The provider doesn\'t read the value back, so a plan doesn\'t show if someone changed it in Keycloak. The check puts another value into the state, or a block that Keycloak doesn\'t have, and it is still there after a refresh. The examples are the configured values.'),
}
EXPECTED, KNOWN = 'expected behavior', 'known bug'  # why something in accepted.json is hidden
GONE, KEEP = 3, 30  # runs without an issue until it counts as gone, and until it is forgotten
MINOR = ['rule', 'kept', 'not-read']

ACTIONS = {
    'set': 'setting a value', 'change': 'changing the value', 'change-late': 'a new value that is known only after the apply',
    'clear': 'changing it to an empty value', 'clear-late': 'a value that is known only after the apply, and is empty',
    'remove': 'removing the field', 'set-late': 'setting it for the first time, to a value that is known only after the apply',
    'remove-one': 'removing one element', 'change-late-element': 'one element that is known only after the apply',
    'add': 'adding it to an existing object', 'update': 'any other change while it is set',
    'key-change': 'changing the value of a key', 'key-change-late': 'a new value of a key that is known only after the apply',
    'key-clear': 'changing the value of a key to an empty text', 'key-remove': 'removing a key',
    'key-clear-late': 'a value of a key that is known only after the apply, and is empty', 'key-add-empty': 'adding a key with an empty value',
    'key-set-late': 'a new key with a value that is known only after the apply', 'create': 'creating the object with a value',
    'create-empty': 'creating the object with an empty value', 'create-unset': 'creating the object without the field',
    'create-late': 'creating the object with a value that is known only after the apply', 'import': 'an import with a value',
    'import-empty': 'an import with an empty value', 'import-unset': 'an import without the field', 'import-update': 'the first change after an import',
    'ignore-change': 'another value', 'ignore-clear': 'an empty value', 'ignore-remove': 'removing the field',
}
BASES = {'few': 'if hardly anything else is set', 'all': 'if almost everything else is set'}


def notation(x):
    """Durations, certificates and lists in the values of a map can be written in several ways."""
    m = re.fullmatch(r'"(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?"', x)
    if m and x != '""':
        return sum(int(n or 0) * f for n, f in zip(m.groups(), (3600, 60, 1)))
    if x.startswith(('{', '[{')):
        def text(m):
            y = notation(m.group(0))
            return str(y) if y != m.group(0) else '"' + ','.join(sorted(re.split(',|##', m.group(1)))) + '"'
        return re.sub(r'"((?:[^"\\]|\\.)*)"', text, x)
    return re.sub(r'-----(BEGIN|END) [A-Z ]+-----|\\n', '', x) if '-----BEGIN' in x else x


def same(a, b):
    """Compare two texts of values. Empty values count as the same, because Keycloak doesn't distinguish them."""
    def normal(x):
        return ['null' if y in EMPTY else notation(y) for y in x.split(' ; ')]
    a, b = normal(a), normal(b)
    return a == b or (set(a) | set(b)) == {'null'} or sorted(a) == sorted(b)


def without_empty_keys(x):
    return re.sub(r',\s*}$', '}', re.sub(r'[^{},]+ = ""(, )?', '', x))


def is_empty(x):
    return all(y in EMPTY for y in x.split(' ; '))


def blockish(x):
    return 'null' if is_empty(x) else 'block'


def issues(s, default):
    """Return the kinds of issues in one step, with the field that has it if it isn't the checked one."""
    action, flags = s['action'], s['flags']
    computed, block = 'C' in flags, 'B' in flags
    before, config, plan, after = s['before'], s['config'], s['plan'], s['after']
    out = []
    if s.get('error'):
        if 'crash in' in s['error']:
            return [('crash', None)]
        fixed = re.search("(can ?not|can't) (be changed|change the)", s['error'], re.I)
        # after an error in the apply, the check has created a new object with the same configuration
        if s.get('refused') and not fixed and (s['stage'] == 'apply' or s['origin'] in ('object', 'sibling', 'allowed')):
            return [('refused', None)]
        if s['stage'] not in ('apply', 'read', 'destroy') or not s.get('status'):
            return []
        # Keycloak says that before it looks at the new value, so it doesn't matter if that one is valid
        if s['status'] == 400 and fixed and not s.get('replaced') and not action.startswith(('create', 'import')):
            return [('fixed-value', None)]
        # a made-up value, or the ID of an object that is gone, can't work
        # but an internal server error is always wrong, if the value has no ID or name that only exists in another test
        internal = s['status'] == 500 and s['origin'] == 'other test' and not re.search(r'[0-9a-f]{8}-[0-9a-f]{4}-|tf.acc|"[\w-]{22}"', config)
        if not internal and (s['origin'] not in ('object', 'sibling', 'allowed', 'empty') or action in ('set', 'key-add-empty') and s['origin'] != 'allowed'):
            return []
        # an empty text is no valid value for many fields, but a list, a block or a field that isn't set should work
        if s['origin'] == 'empty' and action not in ('remove', 'create-unset', 'key-remove') and (s['status'] != 500 or config == '""'):
            return []
        if s['status'] in (404, 500):
            return [('server-error', None)]
        if s['status'] != 400:
            return []
        return [('rejected' if action in ('remove', 'create-unset', 'key-remove') else 'rule', None)]
    if action == 'reference':
        return [] if plan == '(late)' or same(plan, after) else [('other-changed', None)]
    if action.startswith('secret'):
        return [('secret', None)] if s.get('sent') == 'no' else []
    if action == 'update' and not s.get('others'):
        return []
    if s.get('lost'):
        return [('import-lost', None)]
    if action == 'import-update':
        return []
    if block:
        # the fields in the block are checked on their own
        before, config, plan, after = map(blockish, (before, config, plan, after))
    if action.startswith('ignore'):
        return [] if same(after, before) else [('ignore-changes', None)]
    if s.get('skipped'):
        return [] if same(config, before) else [('ignored-late', None)]
    for k in s.get('inconsistent') or []:
        out.append(('inconsistent', None if k == s['field'].split('.')[0] else k))
    late = 'late' in action
    imported = action.startswith('import')
    if block and is_empty(config):
        # a block can only be left out, there is no empty one
        action = {'clear': 'remove', 'create-empty': 'create-unset', 'import-empty': 'import-unset'}.get(action, action)
    if action in ('remove', 'create-unset', 'import-unset'):
        if computed:
            pass
        elif action == 'remove' and s.get('no_change') and not is_empty(before):
            if default is None or default != before:
                out.append(('kept', None))
        elif action == 'remove' and s.get('next') is not None and not same(plan, after):
            out.append(('not-written', None))
        elif action != 'remove' and plan != '(late)' and not same(plan, after) and not (is_empty(plan) and s.get('next') is None and not imported):
            out.append(('import-unset' if imported else 'every-plan', None))
    elif not same(after, config):
        if imported:
            out.append(('import-ignored', None))
        elif s.get('no_change') or same(after, before) and plan != '(late)' and not same(plan, config):
            out.append(('ignored-late' if late else 'ignored', None))
        elif late and same(after, before) and s.get('next') is None:
            out.append(('ignored-late', None))
        elif s.get('next') is not None:
            # Keycloak doesn't store empty values of a map, so only the plan is wrong
            stored = 'key' in action and same(without_empty_keys(after), without_empty_keys(config))
            out.append(('every-plan' if stored else 'not-written', None))
        elif plan == '(late)' or not same(plan, config):
            out.append(('ignored', None))
    elif s.get('next') is not None and not block:
        out.append(('every-plan', None))
    for o in [] if imported else s.get('others') or []:
        name, change = o.split(': ', 1)
        if action == 'update' and name.split('.')[0] == s.get('key'):
            continue  # this is about the field that was changed, which is checked on its own
        planned, real = change.split(' -> ', 1)
        if not same(planned, real) and (not is_empty(planned) or action.startswith(('set', 'add', 'change', 'clear', 'remove'))):
            out.append(('other-changed', name))
    if s.get('reread') and (is_empty(after) and not is_empty(s['reread']) if block else not same(s['reread'], after) and action in ('set', 'create')):
        out.append(('not-read', None))
    return out


RANDOM = re.compile(r'(?P<id>[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})|(?P<key>tf-acc[a-z/-]*\d{6,}(?= = ))|(?<=\d = ")(?P<value>tf-acc[a-z/-]*\d{6,})|(?P<name>tf[ -]acc[a-z/-]*\d{6,})|(?P<certificate>-----BEGIN[^"]*|MII[A-Za-z0-9+/=]{20,})')


def readable(*texts, length=60):
    """Make values readable: replace random names and IDs, and shorten them, but keep their differences visible."""
    texts = only_differences(*texts)
    seen = {kind: list(dict.fromkeys(m.group(0) for x in texts for m in RANDOM.finditer(x) if m.lastgroup == kind)) for kind in RANDOM.groupindex}

    def replace(m):
        values = seen[m.lastgroup]
        return f"<{m.lastgroup}{f' {values.index(m.group(0)) + 1}' if len(values) > 1 else ''}>"
    long = [RANDOM.sub(replace, x) for x in texts]
    out = [shorten(x, length) for x in long]
    if len(set(out)) < len(set(long)):
        # the difference was cut off, so begin shortly before it
        start = max(0, next(i for i, c in enumerate(zip(*(x.ljust(max(map(len, long))) for x in long))) if len(set(c)) > 1) - 15)
        out = [('…' if start else '') + shorten(x[start:], length) for x in long]
    return [{'null': 'not set', 'none': 'no object', '(late)': 'known after apply'}.get(x, x) for x in out]


def shorten(x, length):
    return x if len(x) <= length else x[:length - 1] + '…'


def count(n, word):
    return f"{n:,} {word}{'' if n == 1 else 's'}"


def code(x):
    x = x.replace('|', '\\|').replace('\n', ' ')
    return f'`` {x} ``' if '`' in x else f'`{x}`'


def only_differences(*texts):
    """Leave out the keys or elements that are the same in all of these values."""
    values = [x for x in texts if x not in EMPTY]
    if len(set(values)) < 2 or max(len(RANDOM.sub('<name 1>', x)) for x in values) <= 50:
        return list(texts)
    for form, separator in ((r'\[?\{.*\}\]?', r', (?=[\w.-]+ = )'), (r'\[".*"\]', r', (?=")')):
        if all(re.fullmatch(form, x, re.S) for x in values):
            break
    else:
        return list(texts)
    left, right = ('[', ']') if separator.endswith('")') else ('{', '}')
    parts = {x: re.split(separator, x.strip('[{}]')) for x in values}
    common = set.intersection(*map(set, parts.values()))
    return [x if x not in parts else left + ', '.join([y for y in parts[x] if y not in common] + (['…'] if common else [])) + right for x in texts]


def example(e, kind=''):
    if e.get('error'):
        m = re.search(r'(\d{3} [A-Z][A-Za-z ]+)\. Response body: (.*)', e['error'], re.S)
        message = m.group(1) if m else e['error']
        # the most useful part of Keycloak's answer
        for part in ('errorMessage', 'error_description', 'error') if m else ():
            detail = re.search(f'"{part}":"([^"]+)"', m.group(2))
            if detail and 'consult the server log' not in detail.group(1):
                message += ': ' + detail.group(1)
                break
        before, config, message = readable(e['before'], e['config'], message, length=110)
        if e['action'] == 'update':
            return f'the value is {code(shorten(config, 50))}, and `{e["key"]}` changes: {message}'
        return f'{code(shorten(before, 50))} → {code(shorten(config, 50))}: {message}'
    if e.get('lost'):
        return '<br>'.join(code(readable(x, length=90)[0]) for x in e['lost'][:4]) + (f'<br>and {len(e["lost"]) - 4} more' if len(e['lost']) > 4 else '')
    if e.get('other') or e['action'] == 'reference':
        planned, _, real = e['other'].partition(': ')[2].partition(' -> ') if e.get('other') else (e['plan'], '', e['after'])
        before, config, planned, real = readable(e['before'], e['config'], planned, real)
        if e['before'] == 'none':
            return f'planned {code(planned)}, Keycloak has {code(real)}'
        return f'`{e["field"] if e.get("other") else e["key"].split(".")[1]}`: {code(before)} → {code(config)}. Planned {code(planned)}, Keycloak has {code(real)}'
    if kind == 'not-read':
        return code(readable(e['reread'] if is_empty(e['config']) else e['config'])[0])
    if kind == 'inconsistent':
        before, config, first, final = readable(e['before'], e['config'], e['late_plan'], e['plan'])
        return f'{code(before)} → {code(config)}. The plan shows {code(first)}, but the apply {code(final)}'
    before, config, after = readable(e['before'], e['config'], e['after'])
    return f'{code(before)} → {code(config)}, Keycloak has {code(after)}'


def clarity(e, kind):
    """The best example has the smallest number: only one thing changes in it, and nothing is left out."""
    keys = [set(re.findall(r'([\w.-]+) = ', e[x])) if e[x].startswith('{') else set() for x in ('before', 'config')]
    return (all(keys) and len(keys[0] ^ keys[1]) > 1 or e['before'] == e['config']) * 4 + (e['before'] == 'none') * 2 + ('…' in example(e, kind))


def candidates(steps, configs, fields):
    """The steps that make the best examples, with their complete configurations. The first one is the best, and each action has only one."""
    blocks = {(r, f) for (r, f), x in fields.items() if 'B' in x['flags']}

    def without_empty_blocks(resource, config, path=''):
        """There is no empty block, it has to be left out."""
        if not isinstance(config, dict):
            return config
        out = {}
        for k, v in config.items():
            if (resource, path + k) in blocks and isinstance(v, list):
                v = [without_empty_blocks(resource, x, f'{path}{k}.') for x in v]
                if not v:
                    continue
            out[k] = v
        return out

    def size(s):
        return sum(len(json.dumps(configs.get(s.get(k)) or '')) for k in ('was', 'now', 'takeover'))
    out, actions = [], set()
    # simple changes are easier to understand
    simple = ['change', 'set', 'key-change', 'change-late', 'key-change-late', 'set-late', 'add', 'remove', 'create', 'create-unset', 'clear']

    def rank(x):
        action = x[1]['action']
        return x[0] // 2, simple.index(action) if action in simple else len(simple), ('few', 'test', 'all').index(x[1]['base']), size(x[1])
    for _, s in sorted(steps, key=rank):
        if s['action'] in actions or not s.get('now'):
            continue
        actions.add(s['action'])
        required = [f for (r, f), x in fields.items() if r == s['resource'] and 'R' in x['flags'] and '.' not in f]
        world = [{**o, 'config': without_empty_blocks(o['type'], o['config'])} for o in configs.get(s.get('world')) or []]
        out.append({'world': world, 'required': required, **{k: s[k] for k in ('resource', 'field', 'action', 'key', 'config', 'error', 'ignored', 'changed', 'test', 'base') if s.get(k)},
                    **{k: without_empty_blocks(s['resource'], configs.get(s.get(k))) for k in ('was', 'now', 'takeover')}})
    return out[:5]


def main():
    a = argparse.ArgumentParser()
    for x in ('fields', 'accepted'):
        a.add_argument('--' + x, required=True)
    for x in ('results', 'summary'):
        a.add_argument('--' + x)
    a.add_argument('--previous')
    a.add_argument('--title', default='Field check')
    a.add_argument('--about', default='')
    a.add_argument('--issues', help='create, reopen and close issues for the findings in this repository, and link them')
    a.add_argument('--preview', help="don't change any issues, but write what would be done with them to this file")
    a.add_argument('--run', default='', help='URL of this run, for the texts of the issues')
    a.add_argument('--reproductions', action='append', default=[], help='results of reproduce.py, only what it has reproduced gets an issue')
    a.add_argument('--version', default='', help='versions of the provider, Keycloak and Terraform, for the texts of the issues')
    a.add_argument('--keycloak', default='', help='version of Keycloak, for the examples in the issues')
    a.add_argument('--findings', help='only write the findings to this file, with complete configurations for reproduce.py')
    a.add_argument('files', nargs='+')
    a = a.parse_args()

    fields = {}
    for line in open(a.fields):
        f = json.loads(line)
        d = f.get('default')
        fields[(f['resource'], f['field'])] = {'flags': f['flags'], 'default': d}
    accepted = [dict(x, regex=re.compile('^(?:' + x['fields'] + ')$')) for x in json.load(open(a.accepted))]
    for x in accepted:
        if x.get('why') not in (EXPECTED, KNOWN) or (x['why'] == KNOWN) != ('issue' in x) or not x.get('reason'):
            raise SystemExit(f'{a.accepted}: each rule needs a reason and "why": "{EXPECTED}", or "{KNOWN}" with the URL of an "issue": {x["fields"]}')

    def rule_for(kind, resource, field, action, origin, base=''):
        for x in accepted:
            if kind in x['kinds'] and x['regex'].match(f'{resource}.{field}') and re.fullmatch(x.get('actions', '.*'), action) and re.fullmatch(x.get('origins', '.*'), origin or '') and re.fullmatch(x.get('bases', '.*'), base):
                x['used'] = True
                return x['reason'] if x['why'] == EXPECTED else f"[{KNOWN.capitalize()}]({x['issue']}): {x['reason']}"
        return None

    found, known = {}, {}  # (kind, resource, field) -> issue
    checked, errors, steps, configs = set(), {}, 0, {}
    for file in a.files:
        for line in open(file):
            s = json.loads(line)
            if 'hash' in s:
                configs[s['hash']] = s['content']
            if 'resource' not in s:
                continue
            key = (s['resource'], s['field'])
            if s.get('error') and s.get('stage') != 'apply' or s.get('error') and s['action'] == 'set':
                errors.setdefault(key, s['error'])
            if not s.get('error'):
                checked.add(key)
                steps += 1
            for kind, other in issues(s, (fields.get(key) or {}).get('default')):
                field = other or s['field']
                reason = rule_for(kind, s['resource'], field, s['action'], s.get('origin'), s['base'])
                i = (known if reason else found).setdefault((kind, s['resource'], field), {'actions': collections.OrderedDict(), 'bases': set(), 'example': None, 'reason': reason, 'steps': []})
                i['actions'][(s['action'], s['key'] if s['action'] == 'reference' else s['field'] if other else '')] = 1
                i['bases'].add(s['base'])
                e = {k: s.get(k) for k in ('before', 'config', 'late_plan', 'plan', 'after', 'error', 'lost', 'test', 'action', 'base', 'key', 'field', 'reread')}
                if other:
                    e['other'] = next((o for o in s.get('others') or [] if o.startswith(other + ': ')), other + ': ')
                i['steps'].append((clarity(e, kind), s))
                if i['example'] is None or clarity(e, kind) < clarity(i['example'], kind):
                    i['example'] = e
    # a late value doesn't need its own entry if the same change also fails with a known value
    for key in [k for k in found if k[0] == 'ignored-late']:
        plain = {x for k in ('ignored', 'not-written', 'every-plan') for x, _ in found.get((k,) + key[1:], {'actions': {}})['actions']}
        if all(x.replace('-late', '') in plain for x, _ in found[key]['actions']):
            del found[key]
    # neither does a field that doesn't get its own value when the object is created
    for key in [k for k in found if k[0] == 'other-changed' and all(x.startswith('create') for x, _ in found[k]['actions'])]:
        if any((k,) + key[1:] in found for k in ('not-written', 'every-plan')):
            del found[key]
    # or an error for a change that works with a new object
    for key in [k for k in found if k[0] == 'server-error' and ('refused',) + k[1:] in found]:
        status = {(s.get('status'), s['action'].startswith('create')) for _, s in found[key]['steps']}
        if status <= {(s.get('status'), False) for _, s in found[('refused',) + key[1:]]['steps']}:
            del found[key]

    if a.findings:
        json.dump({f'{kind} {resource}.{field}': {'resource': resource, 'candidates': candidates(i['steps'], configs, fields)}
                   for (kind, resource, field), i in found.items() if kind not in MINOR}, open(a.findings, 'w'), indent=1, sort_keys=True)
        return

    def tidy_issues(source):
        return {f'{kind} {resource}.{field}': {
            'kind': kind, 'resource': resource, 'field': field, 'bases': sorted(i['bases']), 'example': i['example'], 'reason': i['reason'],
            'actions': [x if not y else f'{x}:{y}' for x, y in i['actions']]} for (kind, resource, field), i in source.items()}
    results, known = tidy_issues(found), tidy_issues(known)
    # the version of a write-only field is checked together with it
    checked |= {k for k in fields if k[1].endswith('_wo_version') and (k[0], k[1][:-len('_version')]) in checked}
    missing = {k: rule_for('not-checked', *k, '', '') or errors.get(k, '') for k in fields if k not in checked and 'W' not in fields[k]['flags']}
    old = {}
    if a.previous:
        try:
            old = json.load(open(a.previous))
        except (OSError, ValueError):
            pass
    issues_, problem = [], ''
    if a.issues:
        import issues as github
        try:
            issues_ = github.existing(a.issues)
        except RuntimeError as e:
            problem = str(e)
    tracked = {k for i in issues_ if i['state'] == 'open' for k in i['findings']}

    def looked_at(resource, field):
        # computed fields aren't checked on their own, and a field or resource that is gone can't be checked any more
        return (resource, field) in checked or (resource, field) not in fields and (resource in {r for r, _ in checked} or resource not in {r for r, _ in fields})
    # which test meets which object isn't always the same, so an issue is only new if none of the last runs had it, and only
    # gone if it is missing three times in a row, although the field was checked
    missed, new, gone = {}, [], []
    for k, i in old.get('issues', {}).items():
        missed[k] = 0
    missed.update(old.get('missed', {}))
    was_missed = dict(missed)
    for k in tracked:
        missed.setdefault(k, 0)
    for k in list(missed):
        if k in results or k in known:
            continue
        if looked_at(*k.split(' ', 1)[1].split('.', 1)):
            missed[k] += 1
            if missed[k] == GONE:
                gone.append(k)
            if missed[k] > KEEP and k not in tracked:
                del missed[k]
    if old:
        new = [k for k in results if k not in was_missed and k not in old.get('accepted', {})]
    for k in results:
        missed[k] = 0
    json.dump({'missed': missed, 'issues': results, 'accepted': known, 'checked': sorted('.'.join(k) for k in checked),
               'not_checked': {'.'.join(k): v for k, v in missing.items()}}, open(a.results, 'w'), indent=1, sort_keys=True)
    for x in accepted:
        if 'used' not in x:
            print(f"accepted.json: this rule doesn't match anything any more: {x['fields']} ({', '.join(x['kinds'])})")

    def finished(k):
        """Why a finding doesn't need an issue any more."""
        if k in known:
            return None if known[k]['reason'].startswith(f'[{KNOWN.capitalize()}]') else f"This is expected behavior: {known[k]['reason']}"
        if missed.get(k, 0) >= GONE:
            return f'The field check looked at this again in the last {missed[k]} runs, and did not find it any more. It is probably fixed. If it is found again, the issue is opened again.'
        return None
    if a.issues and (a.preview or not problem):
        try:
            examples = {k: v for f in a.reproductions for k, v in json.load(open(f)).items()}
            shown = {k: v for k, v in examples.items() if 'reason' not in v}
            main_ones = {k: i for k, i in results.items() if i['kind'] not in MINOR}

            def rows(findings):
                return '\n'.join(table(results[findings[0]]['kind'], [results[k] for k in findings], examples=False))
            actions = github.plan(issues_, main_ones, shown, finished, texts.TITLES.get,
                                  lambda findings: texts.body(findings, shown, rows, a.version, a.keycloak, a.run),
                                  lambda findings, edited: texts.again(findings, shown, a.version, a.keycloak, a.run, edited),
                                  lambda text: texts.update(text, a.version, a.keycloak, a.run), a.version)
            if a.preview:
                failed = {k: examples.get(k, {}).get('reason', 'It was not tried.') for k in main_ones if k not in shown}
                open(a.preview, 'w').write(github.preview(actions, failed))
                problem = ''  # issues can be turned off in the repository
            else:
                github.apply(a.issues, issues_, actions)
        except RuntimeError as e:
            problem = str(e)
    if problem:
        print(f'::warning::The issues are not up to date: {problem}')
    links = github.by_finding(issues_) if a.issues else {}
    open(a.summary, 'w').write(summary(a, fields, results, known, missing, checked, steps, (new, gone) if old else None, links, problem, issues_))


def table(kind, items, links=None, examples=True):
    """One row for each field, because the same field often has the same issue in several resources."""
    out = ['| Field | Resource | When |' + (' Example |' if examples else '') + (' Issue |' if links else ''), '|---|---|---|' + '---|' * (bool(examples) + bool(links))]
    rows = collections.defaultdict(list)
    for i in items:
        rows[i['field']].append(i)
    for field, items in sorted(rows.items(), key=lambda x: (-len(x[1]), min(i['resource'] for i in x[1]), x[0])):
        text = when({'kind': kind, 'actions': list(dict.fromkeys(a for i in items for a in i['actions'])), 'bases': sorted({b for i in items for b in i['bases']})})
        names = ', '.join(sorted(i['resource'][len('keycloak_'):] for i in items))
        best = min((i['example'] for i in items), key=lambda e: clarity(e, kind))
        row = f"| {'several' if field == '*' else '`' + field + '`'} | {f'**{len(items)} resources:** ' if len(items) > 1 else ''}{names} | {text} |" + (f' {example(best, kind)} |' if examples else '')
        if links:
            row += f" {issue_links((f'{kind} {i["resource"]}.{field}' for i in items), links)} |"
        out.append(row)
    return out


def issue_links(keys, links):
    found = {links[k]['number']: links[k] for k in keys if k in links}
    return ', '.join(f"[#{n}]({i['url']}){'' if i['state'] == 'open' else ' (closed)'}" for n, i in sorted(found.items()))


def summary(a, fields, results, known, missing, checked, steps, changes, links, problem, issues):
    main_ones = {k: i for k, i in results.items() if i['kind'] not in MINOR}
    where = {(i['resource'], i['field']) for i in main_ones.values()}
    n_fields = sum('W' not in f['flags'] for f in fields.values())
    out = [f'# {a.title}', '']
    if a.about:
        out += [a.about, '']
    out += [f"**{count(len(where), 'field')} of {count(len({r for r, _ in where}), 'resource')} {'has' if len(where) == 1 else 'have'} issues.** "
            f'{len([k for k in checked if k in fields and 'W' not in fields[k]['flags']]):,} of {n_fields:,} fields were checked with {steps:,} changes on a real Keycloak.', '']
    if problem:
        out += [f'The issues are not up to date: {problem}', '']
    for state in ('new', 'reopened', 'closed'):
        changed = sorted((i for i in issues if i.get('change') == state), key=lambda i: i['number'])
        if changed:
            out += [f'**{count(len(changed), f"{state} issue")}:** ' + ', '.join(f"[#{i['number']}]({i['url']})" for i in changed), '']
    if changes:
        if any(changes):
            out += ['## Since the last run', '']
            for title, keys in zip(('New', 'Gone'), changes):
                rows = collections.defaultdict(list)
                for k in keys:
                    kind, name = k.split(' ', 1)
                    resource, field = name.split('.', 1)
                    rows[(resource, kind)].append(('`' + field + '`' if field != '*' else 'several fields') + (f' ({issue_links([k], links)})' if k in links else ''))
                if rows:
                    out += [f'**{title}:**', ''] + [f"- **{KINDS[kind][0]}:** {resource}, {', '.join(sorted(names))}" for (resource, kind), names in sorted(rows.items())] + ['']
        else:
            out += ['Nothing is new since the last run.', '']
    out += ['## Kinds of issues', '', '| Issue | Fields | What happens |', '|---|---|---|']
    groups = collections.defaultdict(list)
    for i in results.values():
        groups[i['kind']].append(i)
    order = [k for k in KINDS if k in groups]
    for k in order:
        if k not in MINOR:
            out.append(f'| [{KINDS[k][0]}](#user-content-{k}) | {len(groups[k])} | {KINDS[k][1]} |')
    minor = [k for k in order if k in MINOR]
    if minor:
        out += ['', 'Less important, often intended:', '', '| Issue | Fields | What happens |', '|---|---|---|']
        out += [f'| [{KINDS[k][0]}](#user-content-{k}) | {len(groups[k])} | {KINDS[k][1]} |' for k in minor]
    out += ['', '## Fields', '', 'Examples are written as `old value` → `configured value`. `<name>`, `<id>`, `<key>` and so on stand for random values, with a number if there are several.', '']
    for k in order:
        rows = table(k, groups[k], links if k not in MINOR else None)
        head = f'<a id="{k}"></a>\n\n### {KINDS[k][0]} ({len(groups[k])})\n\n'
        if k in MINOR or len(groups[k]) > 60:
            out += [head + '<details><summary>Show the fields</summary>', ''] + rows + ['', '</details>', '']
        else:
            out += [head + '\n'.join(rows), '']
    if known:
        for title, bug in (('Known bugs that are hidden above', True), ('Expected behavior', False)):
            reasons = collections.defaultdict(list)
            for i in known.values():
                if i['reason'].startswith(f'[{KNOWN.capitalize()}]') == bug:
                    reasons[i['reason']].append(f"{i['resource']}.{i['field']}")
            if reasons:
                out += [f'<details><summary>{title}: {count(len({x for l in reasons.values() for x in l}), 'field')}</summary>', '', '| Reason | Fields |', '|---|---|']
                out += [f"| {r} | {', '.join('`' + x + '`' for x in sorted(set(l)))} |" for r, l in sorted(reasons.items(), key=lambda x: -len(x[1]))]
                out += ['', '</details>', '']
    if missing:
        out += [f'<details><summary>Not checked: {count(len(missing), 'field')}</summary>', '', '| Field | Reason |', '|---|---|']
        out += [f"| `{r}.{f}` | {readable(e, length=200)[0].replace('|', chr(92) + '|') or 'No test creates an object with this field'} |" for (r, f), e in sorted(missing.items())]
        out += ['', '</details>', '']
    return '\n'.join(out) + '\n'


def when(i):
    others = [x.partition(':')[2] for x in i['actions'] if not x.startswith('reference:')]
    names = [x.partition(':')[2].split('.', 1) for x in i['actions'] if x.startswith('reference:')]
    if names:
        text = 'when ' + ' or '.join(f"`{field}` of the `{resource[len('keycloak_'):]}` that it refers to" for resource, field in names) + ' changes'
        return when(dict(i, actions=[x for x in i['actions'] if not x.startswith('reference:')])) + '; ' + text if any(others) else text
    if any(others) and all(x.startswith('create') for x in i['actions']):
        return 'when the object is created'
    if any(others):
        # this field changes, or gets another planned value, when something else is changed
        names = list(dict.fromkeys(x for x in others if x))
        text = 'when ' + (' or '.join(f'`{x}`' for x in names) if len(names) < 3 else f'`{names[0]}`, `{names[1]}` or another field') + ' changes'
        return text + (' to a value that is known only after the apply' if i['kind'] == 'inconsistent' else '')
    words = []
    if i['kind'] == 'not-read':
        return 'a block that Keycloak doesn\'t have' if 'create-empty' in i['actions'] else 'another value'
    for x in i['actions']:
        w = ACTIONS.get(x, x)
        if w not in words:
            words.append(w)
    text = '; '.join(words[:3]) + ('; and others' if len(words) > 3 else '')
    if len(i['bases']) == 1 and i['bases'][0] in BASES:
        text += f" ({BASES[i['bases'][0]]})"
    return text


if __name__ == '__main__':
    main()
