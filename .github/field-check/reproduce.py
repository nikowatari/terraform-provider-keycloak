#!/usr/bin/env python3
"""Make an example for each finding, and run it with real Terraform, like a reader of the issue would do.

reproduce.py --findings findings.json --out reproductions.json --provider <folder with the provider binary>
             --servers plain=<url>,preview=<url>,v1=<url> [--login user:password] [--threads 4] [--shard 1/3] [--only regex]

The examples use the values with which the check has found the problem. Only the IDs that Keycloak has created are replaced by references
to the other resources of the example. Each finding has a few candidates. The first one that shows the problem is used.
"""
import argparse
import collections
import concurrent.futures
import json
import os
import re
import subprocess
import tempfile
import threading
import urllib.error
import urllib.parse
import urllib.request

# Keycloak features of the servers. The examples should work with a normal Keycloak, if possible.
FEATURES = {'plain': '', 'preview': 'preview', 'v1': 'preview,admin-fine-grained-authz:v1'}
FIRST = {'v1': r'keycloak_(group|users|openid_client|identity_provider_token_exchange_scope)_permissions?$',
         'preview': r'keycloak_(workflow|(kubernetes|spiffe)_identity_provider)$'}
# these need a plugin or a file on the server
SPECIAL = {'keycloak_custom_user_federation', 'keycloak_generic_client_authorization_policy', 'keycloak_openid_client_js_policy',
           'keycloak_realm_keystore_java_keystore'}
ID = re.compile(r'"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"')
OWN = {'name', 'alias', 'client_id', 'username', 'realm'}  # an equal value isn't a reference in these fields
SETS = {'authentication_flow_binding_overrides'}  # blocks that have no order
ORDER = ['realm_id', 'realm', 'resource_server_id', 'organization_id', 'client_scope_id', 'client_id', 'alias', 'name', 'username']
SECRET = re.compile(r'(secret|password|private_key|credential)$')

HEADER = '''terraform {
  required_providers {
    keycloak = {
      source = "keycloak/keycloak"
    }
  }
}

provider "keycloak" {
  url       = "http://localhost:8080"
  client_id = "admin-cli"
  username  = "admin"
  password  = "admin"
}
'''


class CantShow(Exception):
    """This step doesn't make an example that shows the problem."""


def quote(s):
    return json.dumps(s, ensure_ascii=False).replace('${', '$${').replace('%{', '%%{')


def late(value):
    return isinstance(value, dict) and set(value) == {'__late__'}


def strings(v):
    if isinstance(v, str):
        yield v
    for x in v.values() if isinstance(v, dict) else v if isinstance(v, list) else ():
        yield from strings(x)


def plain(v):
    """The configuration with all values, also the ones that are known only after the apply."""
    if late(v):
        return v['__late__']
    return {k: plain(x) for k, x in v.items()} if isinstance(v, dict) else [plain(x) for x in v] if isinstance(v, list) else v


def get_late(v, path=()):
    """Return the path and the value that is known only after the apply."""
    if late(v):
        return path, v['__late__']
    for k, x in v.items() if isinstance(v, dict) else enumerate(v) if isinstance(v, list) else ():
        found = get_late(x, path + (k,))
        if found:
            return found
    return None


def put_late(v, path):
    """Mark the value at the same place in the older configuration, if there is one."""
    if not path:
        return {'__late__': v}
    k = path[0]
    if isinstance(v, dict) and k in v:
        return {**v, k: put_late(v[k], path[1:])}
    if isinstance(v, list) and isinstance(k, int) and k < len(v):
        return v[:k] + [put_late(v[k], path[1:])] + v[k + 1:]
    raise KeyError(k)


class Example:
    """The Terraform configuration of a step: one object, and everything that it refers to."""

    def __init__(self, step, everything=False):
        self.type, self.step = step['resource'], step
        self.refs = {}  # value -> expression, field, object, see refer_to
        world = [dict(o) for o in step.get('world') or []]
        for o in world:
            if o['type'] == 'keycloak_realm' and o.get('data') and o['values'].get('id') != 'master':
                # the realm of the tests, which doesn't exist anywhere else
                settings = {k: True for k in ('organizations_enabled', 'admin_permissions_enabled') if k in o['values']}
                o.update(data=False, config={'realm': o['values']['id'], **settings}, implied=True)
        configs = [step[k] for k in ('was', 'now', 'takeover') if step.get(k)]
        realms = {c[k] for c in configs + [o['config'] for o in world] for k in ('realm_id', 'realm') if isinstance(c.get(k), str)}
        for name in sorted(realms - {'master'}):
            if self.type != 'keycloak_realm' and not any(o['type'] == 'keycloak_realm' and o['values'].get('id') == name for o in world):
                world.insert(0, {'type': 'keycloak_realm', 'config': {'realm': name}, 'values': {'id': name}})
        world = [o for n, o in enumerate(world) if not any(o['type'] == p['type'] and o['config'] == p['config'] for p in world[:n])]
        world.sort(key=lambda o: o['type'] != 'keycloak_realm')
        self.refer_to(world)
        if not everything:
            world = self.needed(world, configs)
            self.refer_to(world)
        if everything:
            # there can be dependencies that the configuration doesn't show, so keep the order of the test
            for n, o in enumerate(world[1:], 1):
                o['after'] = world[n - 1]['address']
        # the realm of the tests has settings that only some resources need
        types = {self.type} | {o['type'] for o in world}
        fields = {k for c in configs + [o['config'] for o in world] for k in c}
        for o in world:
            if o.get('implied') and not (any('organization' in t for t in types) or 'organization_id' in fields):
                o['config'].pop('organizations_enabled', None)
            if o.get('implied') and not any('admin_permissions' in t for t in types):
                o['config'].pop('admin_permissions_enabled', None)
        self.objects = world

    def refer_to(self, world):
        """Name the objects, and find out how to refer to their values."""
        self.refs = {}
        count, number = collections.Counter(o['type'] for o in world), collections.Counter()
        for o in world:
            label = o['type'][len('keycloak_'):]
            if count[o['type']] > 1:
                number[o['type']] += 1
                label += f"_{number[o['type']]}"
            o['label'] = label
            o['address'] = ('data.' if o.get('data') else '') + f"{o['type']}.{label}"
        # the IDs first, because other objects can contain them as well
        for o, k, value in sorted(((o, k, v) for o in world for k, v in o['values'].items()), key=lambda x: x[1] != 'id'):
            if len(value) > 3 and not (o['type'] == 'keycloak_realm' and k != 'id'):
                self.refs.setdefault(value, (f"{o['address']}.{k}", k, o))

    def needed(self, world, configs):
        """The objects that the configurations refer to, directly or through others."""
        found, todo = set(), [(c, None) for c in configs]
        while todo:
            config, me = todo.pop()
            text = self.body(config, me=me)
            for o in world:
                if id(o) not in found and re.search(rf"(?<![\w.]){re.escape(o['address'])}\.", text):
                    found.add(id(o))
                    todo.append((o['config'], o))
        return [o for o in world if id(o) in found]

    def value(self, v, field, own=False, me=None):
        if late(v):
            return 'terraform_data.value.output'
        if isinstance(v, str):
            ref = self.refs.get(v)
            if ref and ref[2] is not me:
                expression, k, o = ref
                same = own and field in OWN and k in OWN and not (field == 'realm' and o['type'] == 'keycloak_realm')
                if not same:
                    return expression
            return quote(v)
        if isinstance(v, bool):
            return 'true' if v else 'false'
        if isinstance(v, list):
            items = [self.value(x, field, me=me) for x in v]
            if sum(map(len, items)) < 100:
                return '[' + ', '.join(items) + ']'
            return '[\n' + ''.join(f'{x},\n' for x in items) + ']'
        if isinstance(v, dict):
            keys = [(k if re.fullmatch(r'[A-Za-z_][A-Za-z0-9_-]*', k) else quote(k), self.value(x, k, me=me)) for k, x in sorted(v.items())]
            return '{\n' + ''.join(f'{k} = {x}\n' for k, x in keys) + '}' if keys else '{}'
        return str(v)

    def body(self, config, top=True, me=None):
        out, blocks = [], []
        for k, v in sorted(config.items(), key=lambda x: (ORDER.index(x[0]) if x[0] in ORDER else 99, x[0])):
            if isinstance(v, list) and v and all(isinstance(x, dict) and not late(x) for x in v):
                blocks += [f'\n{k} {{\n{self.body(x, False, me)}}}\n' for x in v]
            else:
                out.append(f'{k} = {self.value(v, k, top, me)}\n')
        return ''.join(out) + ''.join(blocks) if out else ''.join(blocks).lstrip('\n')

    def render(self, config, changed=None, uses=None):
        """Return the whole configuration. changed is another object with a new value, uses is a field that something else uses."""
        out = [HEADER]
        for o in self.objects:
            c = dict(o['config'])
            if changed and changed[0] == o['values'].get('id'):
                c[changed[1]] = changed[2]
            after = f"\ndepends_on = [{o['after']}]\n" if o.get('after') else ''
            kind = 'data' if o.get('data') else 'resource'
            out.append(f"\n{kind} \"{o['type']}\" \"{o['label']}\" {{\n{self.body(c, me=o)}{after}}}\n")
        found = get_late(config)
        if found:
            out.append(f'\nresource "terraform_data" "value" {{\ninput = {self.value(found[1], "")}\n}}\n')
        more = ''
        if self.step.get('ignored'):
            more += f"\nlifecycle {{\nignore_changes = [{self.step['field'].split('.')[0]}]\n}}\n"
        if self.objects and self.objects[-1].get('after'):
            more += f"\ndepends_on = [{self.objects[-1]['address']}]\n"
        out.append(f'\nresource "{self.type}" "example" {{\n{self.body(config)}{more}}}\n')
        if uses:
            name, *rest = uses.split('.')
            expression = f'{self.type}.example.{name}' + ''.join(f'[0].{x}' for x in rest)
            if name in SETS and rest:
                expression = f'one({self.type}.example.{name}[*].{rest[0]})'
            if SECRET.search(uses):
                expression = f'nonsensitive({expression})'
            out.append(f'\n# something else that uses the value\nresource "terraform_data" "uses" {{\ninput = {expression}\n}}\n')
        text = subprocess.run(['terraform', 'fmt', '-'], input=''.join(out), capture_output=True, text=True)
        if text.returncode:
            raise CantShow('the configuration is not valid: ' + text.stderr[:300])
        unknown = ID.search(text.stdout)
        if unknown:
            raise CantShow('it uses the ID of an unknown object: ' + unknown.group(0))
        return text.stdout


def script(example, kind, field, uses_first=True):
    """Return the commands of the example in their order: (command, configuration). uses_first is false if the resource that uses the
    value should only be there for the last apply."""
    s = example.step
    now, was, takeover = s['now'], s.get('was'), s.get('takeover')
    uses = field if kind in ('other-changed', 'import-unset') and field != '*' else None
    found = get_late(now)
    if found and was:
        try:
            was = put_late(was, found[0])
        except KeyError:
            pass  # the value is set for the first time
    if s.get('changed'):
        name = s['key'].split('.')[1]
        new = json.loads(s['config'])
        return [('apply', example.render(now, None, uses)), ('apply', example.render(now, (s['changed'], name, new), uses)), ('plan', None)]
    if takeover:
        first = [('apply', example.render(takeover)), ('state rm', None)]
        if s['action'] == 'import-update':
            return first + [('apply', example.render(was)), ('apply', example.render(now)), ('plan', None)]
        return first + [('apply', example.render(now, None, uses)), ('plan', None)]
    if was:
        return [('apply', example.render(was, None, uses if uses_first else None)), ('apply', example.render(now, None, uses)), ('plan', None)]
    return [('apply', example.render(now, None, uses)), ('plan', None)]


PROGRESS = re.compile(r'^\S+: (Refreshing state|Reading|Read complete|Still \w+|Creating|Creation complete|Modifying|Modifications complete|'
                      r'Destroying|Destruction complete)')


def clean(text):
    """The output of Terraform without the lines about the progress, and without the warning about the local build of the provider."""
    text = re.sub(r'^[╷╵]\n?|^│ ?', '', text, flags=re.M)
    text = re.sub(r'^Warning: Provider development overrides are in effect.*?published\s+releases\.\n', '', text, flags=re.S | re.M)
    lines = [x.rstrip() for x in text.split('\n') if not PROGRESS.match(x)]
    return re.sub(r'\n{3,}', '\n\n', '\n'.join(lines)).strip()


class Terraform:
    def __init__(self, folder, provider, url, login):
        self.folder, self.url, self.login = folder, url, login
        rc = os.path.join(folder, 'rc')
        with open(rc, 'w') as f:
            f.write(f'provider_installation {{\n  dev_overrides {{ "keycloak/keycloak" = "{provider}" }}\n  direct {{}}\n}}\n')
        self.env = {k: v for k, v in os.environ.items() if k in ('PATH', 'HOME', 'TMPDIR')}
        self.env.update(TF_CLI_CONFIG_FILE=rc, CHECKPOINT_DISABLE='1', TF_IN_AUTOMATION='1')

    def call(self, *args):
        return subprocess.run(['terraform', *args], cwd=self.folder, env=self.env, capture_output=True, text=True, timeout=300)

    def run(self, *args):
        r = self.call(*args)
        return r.returncode, clean(r.stdout + r.stderr)

    def write(self, text):
        for a, b in (('"http://localhost:8080"', self.url), ('username  = "admin"', self.login[0]), ('password  = "admin"', self.login[1])):
            text = text.replace(a, a[:a.index('"')] + quote(b), 1)
        with open(os.path.join(self.folder, 'main.tf'), 'w') as f:
            f.write(text)

    def plan(self):
        """Return the exit code (0: no changes, 1: error, 2: changes), the output, and the plan as JSON."""
        code, text = self.run('plan', '-no-color', '-detailed-exitcode', '-out=plan')
        text = re.sub(r'\n+─+\n+Saved the plan to.*', '', text, flags=re.S).strip()
        return code, text, json.loads(self.call('show', '-json', 'plan').stdout) if code != 1 else None

    def state(self, address):
        return state_of({'prior_state': json.loads(self.call('show', '-json').stdout or '{}')}, address)


def at(values, path):
    for k in path.split('.'):
        if isinstance(values, list):
            values = values[0] if values else None
        values = (values or {}).get(k)
    return values


def state_of(plan, address):
    for r in (plan or {}).get('prior_state', {}).get('values', {}).get('root_module', {}).get('resources', []):
        if r['address'] == address:
            return r['values']
    return None


def change_of(plan, address):
    for r in (plan or {}).get('resource_changes', []):
        if r['address'] == address and r['change']['actions'] != ['no-op']:
            return r['change']
    return None


def section(text, address):
    """The part of a plan that shows one resource."""
    m = re.search(rf'^  # {re.escape(address)} .*?^    \}}$', text, re.S | re.M)
    return m.group(0) if m else ''


def errors_of(text):
    m = re.search(r'^Error: .*', text, re.S | re.M)
    parts = re.split(r'\n(?=Error: )', m.group(0)) if m else []
    return [re.sub(r'\n\n  with .*?(\n\n|$)', r'\n\n', p, flags=re.S).strip() for p in parts]


def empty(v):
    return v in (None, '', 0, False, [], {})


def same(a, b):
    def normal(v):
        return sorted(map(str, v)) if isinstance(v, list) else v
    return normal(a) == normal(b) or empty(a) and empty(b)


def judge(kind, field, example, results):
    """Return what the example shows. If it doesn't show the problem, raise CantShow."""
    s, address = example.step, f'{example.type}.example'
    applies = [r for r in results if r['command'] == 'apply']
    last, plan = applies[-1], results[-1]
    errors = errors_of(last['output']) if last['code'] else []
    if kind == 'crash':
        if not re.search('panic|crashed|did not respond', last['output']):
            raise CantShow('there is no crash')
        return {'output': '\n\n'.join(errors)[:3000]}
    if kind == 'inconsistent' or kind == 'import-unset' and errors:
        wanted = [e for e in errors if 'inconsistent final plan' in e or kind == 'import-unset' and 'template interpolation' in e]
        if not wanted:
            raise CantShow('the apply does not fail with an inconsistent plan: ' + ' '.join(errors)[:300])
        return {'output': wanted[0]}
    if kind in ('server-error', 'rejected', 'refused', 'fixed-value'):
        m = re.search(r'\d{3} [A-Z][A-Za-z ]+(?=\. Response)', s.get('error') or '')
        words = m.group(0) if m else ' '.join((s.get('error') or '').split()[:8])
        wanted = [e for e in errors if words in ' '.join(e.split())]
        if not wanted:
            raise CantShow(f'the apply does not fail with "{words}": ' + (' '.join(errors)[:300] or 'it succeeds'))
        return {'output': wanted[0], 'planned': section(last['output'], address)}
    if kind == 'other-changed' and any('inconsistent final plan' in e and 'terraform_data.uses' in e for e in errors):
        return {'output': next(e for e in errors if 'terraform_data.uses' in e)}
    if last['code']:
        raise CantShow('the apply fails: ' + ' '.join(errors)[:300])
    if plan['code'] == 1:
        raise CantShow('the plan fails: ' + ' '.join(errors_of(plan['output']))[:300])
    state, change = state_of(plan['json'], address), change_of(plan['json'], address)
    if state is None:
        raise CantShow('the object is gone')
    if kind == 'import-lost':
        removed = section(last['output'], address)
        if not re.search(r'^ +- .*-> null', removed, re.M):
            raise CantShow('nothing is removed')
        return {'output': removed, 'shown_by': 'apply'}
    value, old = at(state, field), at(last.get('before') or {}, field)
    if kind == 'ignore-changes':
        if same(value, old) and (value == old or not field.endswith('_ordered')):
            raise CantShow('the value stays the same')
        return {'output': section(last['output'], address), 'value': value, 'old': old, 'shown_by': 'apply'}
    if kind == 'ignored':
        if plan['code'] or same(value, at(plain(s['now']), field)):
            raise CantShow('the change is not ignored')
        return {'output': plan['output'], 'value': value, 'old': old}
    if kind in ('other-changed', 'import-unset'):
        used = section(plan['output'], 'terraform_data.uses')
        if not used:
            raise CantShow('the next plan does not change what uses the value')
        return {'output': used, 'value': value}
    # the next plan shows a change again
    shown, name = section(plan['output'], address), field.split('.')[0]
    if kind == 'import-ignored' and not change and not same(value, at(plain(s['now']), field)):
        return {'output': plan['output'], 'value': value}
    if not change or not shown:
        raise CantShow('the next plan shows no change')
    if same((change['before'] or {}).get(name), (change['after'] or {}).get(name)) and not (change.get('after_unknown') or {}).get(name):
        raise CantShow('the next plan changes something else')
    return {'output': shown, 'value': value}


def delete_realms(url, login, realms):
    """The next example can use the same names."""
    try:
        data = urllib.parse.urlencode({'grant_type': 'password', 'client_id': 'admin-cli', 'username': login[0], 'password': login[1]}).encode()
        token = json.load(urllib.request.urlopen(f'{url}/realms/master/protocol/openid-connect/token', data, timeout=60))['access_token']
        for realm in realms:
            request = urllib.request.Request(f'{url}/admin/realms/{urllib.parse.quote(realm)}', method='DELETE', headers={'Authorization': f'Bearer {token}'})
            try:
                urllib.request.urlopen(request, timeout=60)
            except urllib.error.HTTPError as e:
                if e.code != 404:
                    raise
    except (OSError, ValueError) as e:
        print(f'the realms {realms} were not deleted: {e}')


busy = collections.defaultdict(threading.Lock)  # two examples with the same realm can't run at the same time


def try_example(step, everything, kind, field, url, options, uses_first=True):
    """Run one example, and return what it shows."""
    example = Example(step, everything)
    commands = script(example, kind, field, uses_first)
    realms = {o['config']['realm'] for o in example.objects if o['type'] == 'keycloak_realm' and not o.get('data')}
    if example.type == 'keycloak_realm':
        realms |= {step[k]['realm'] for k in ('was', 'now', 'takeover') if step.get(k)}
    realms = sorted(realms - {'master'})
    locks = [busy[url, x] for x in realms]
    for x in locks:
        x.acquire()
    try:
        return run_example(example, commands, kind, field, url, options)
    finally:
        delete_realms(url, options.login, realms)
        for x in locks:
            x.release()


def run_example(example, commands, kind, field, url, options):
    results, step, address = [], example.step, f'{example.type}.example'
    with tempfile.TemporaryDirectory() as folder:
        tf = Terraform(folder, options.provider, url, options.login)
        for n, (command, text) in enumerate(commands):
            r = {'command': command}
            if command == 'state rm':
                r['code'], r['output'] = tf.run('state', 'rm', address)
            elif command == 'plan':
                r['code'], r['output'], r['json'] = tf.plan()
            else:
                tf.write(text)
                if results and results[-1]['command'] == 'apply':
                    r['before'] = tf.state(address)
                r['code'], r['output'] = tf.run('apply', '-no-color', '-auto-approve')
            results.append(r)
            if r['code'] and command != 'plan':
                if any(c == 'apply' for c, _ in commands[n + 1:]):
                    raise CantShow('an earlier apply fails: ' + ' '.join(errors_of(r['output']))[:300])
                break  # after an error in the last apply, the plan isn't interesting
    shown = judge(kind, field, example, results)
    done = [{'command': c, 'config': t} for (c, t), _ in zip(commands, results)]
    return {'action': step['action'], 'key': step.get('key'), 'field': step['field'], 'commands': done, **shown}


def shorten(step, result, field, again):
    """Remove the settings that don't matter. again(step) runs a shorter example, and returns None if it doesn't show the problem."""
    was, now, takeover = (step.get(k) or {} for k in ('was', 'now', 'takeover'))
    keep = {x.split('.')[0] for x in (field, step['field'], step.get('key') or '')} | set(step.get('required', ())) | {'import'}
    if was and not takeover:
        keep |= {k for k in {**was, **now} if was.get(k) != now.get(k)}
    rest = sorted(k for k in {**was, **now, **takeover} if k not in keep)
    if field == '*' or len(rest) < 3:
        return result

    def without(names):
        return {**step, **{k: {n: v for n, v in step[k].items() if n not in names} for k in ('was', 'now', 'takeover') if step.get(k)}}
    removed, todo, tries = set(), [rest], 0
    while todo and tries < 12:
        names = todo.pop(0)
        tries += 1
        shorter = again(without(removed | set(names)))
        if shorter:
            removed |= set(names)
            result = shorter
        elif len(names) > 1:
            todo += [names[:len(names) // 2], names[len(names) // 2:]]
    return result


def reproduce(key, finding, servers, options):
    """Try the candidates of a finding until one shows the problem."""
    kind, name = key.split(' ', 1)
    resource, field = name.split('.', 1)
    if resource in SPECIAL:
        return {'reason': 'It needs a plugin or a file of the acceptance tests on the server.'}
    order = sorted(servers, key=lambda n: (not (n in FIRST and re.match(FIRST[n], resource)), list(FEATURES).index(n)))
    reasons = []
    for step in finding['candidates']:
        for everything in (False, True):
            more = False  # whether the same step can work on another server, or with more objects
            for server in order:
                def run(step, uses_first=True):
                    return {**try_example(step, everything, kind, field, servers[server], options, uses_first), 'features': FEATURES[server]}

                def again(step, uses_first=True):
                    try:
                        return run(step, uses_first)
                    except (CantShow, subprocess.TimeoutExpired, ValueError, KeyError, IndexError, TypeError, AttributeError):
                        return None
                try:
                    return shorten(step, run(step), field, again)
                except CantShow as e:
                    if kind == 'other-changed' and step.get('was') and 'earlier apply' in str(e) and 'terraform_data.uses' in str(e):
                        try:
                            return shorten(step, run(step, False), field, lambda x: again(x, False))
                        except CantShow as other:
                            e = other
                    reasons.append(f"{step['action']}{' (with all objects)' if everything else ''} on {server}: {e}")
                    more = bool(re.search('^an earlier apply fails|^the apply', str(e)))
                except (subprocess.TimeoutExpired, ValueError, KeyError, IndexError, TypeError, AttributeError) as e:
                    reasons.append(f"{step['action']} on {server}: {type(e).__name__} {e}")
                    more = False
                if not more:
                    break
            if not more:
                break
    return {'reason': reasons[-1] if reasons else 'There is no candidate.', 'reasons': reasons}


def main():
    a = argparse.ArgumentParser()
    for x in ('findings', 'out', 'provider', 'servers'):
        a.add_argument('--' + x, required=True)
    a.add_argument('--login', default='admin:admin', type=lambda x: x.split(':', 1))
    a.add_argument('--threads', type=int, default=4)
    a.add_argument('--shard', default='1/1')
    a.add_argument('--only', default='.')
    a = a.parse_args()
    a.provider = os.path.abspath(a.provider)
    # several sets of servers, separated by a semicolon, are used at the same time
    free = [dict(x.split('=', 1) for x in s.split(',')) for s in a.servers.split(';')] * a.threads
    findings = json.load(open(a.findings))
    shard, count = map(int, a.shard.split('/'))
    todo = [k for k in sorted(findings) if re.search(a.only, k)][shard - 1::count]
    out, lock = {}, threading.Lock()

    def one(key):
        with lock:
            servers = free.pop(0)
        try:
            r = reproduce(key, findings[key], servers, a)
        except Exception as e:  # one broken example shouldn't stop the others
            r = {'reason': f'{type(e).__name__}: {e}'}
        with lock:
            free.append(servers)
            out[key] = r
            print(f"{len(out)}/{len(todo)} {'FAIL' if 'reason' in r else 'ok  '} {key}{': ' + r['reason'][:200] if 'reason' in r else ''}", flush=True)
    with concurrent.futures.ThreadPoolExecutor(len(free)) as pool:
        list(pool.map(one, todo))
    with open(a.out, 'w') as f:
        json.dump(out, f, indent=1, sort_keys=True)
    print(f"{sum('reason' not in r for r in out.values())} of {len(out)} findings reproduced")


if __name__ == '__main__':
    main()
