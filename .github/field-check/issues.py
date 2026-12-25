"""Keep an issue for each finding. report.py uses this with --issues <owner/repository>.

Every issue contains a hidden list of its findings:

- A finding that isn't in the list of any issue, open or closed, gets a new one. So it doesn't matter how often this runs, or if the
  title or the text of an issue is changed.
- If a finding of a closed issue is found again, the issue is reopened. Its text gets the versions and the example of this run. If
  somebody has edited the text, only the versions in it change, and the new example goes into the comment.
- If all findings of an open issue are finished, the issue is closed.

Whenever an issue is reopened or closed, a comment says why.
"""
import collections
import hashlib
import json
import re
import subprocess
import time

LABEL = 'field-check'
MARKER = re.compile(r'<!-- field-check: (\[.*?\]) -->', re.S)
WRITTEN = re.compile(r'<!-- field-check-text: (\w+) -->')  # shows if somebody has edited the text since the check wrote it
LIMIT = 100  # changed issues per run, in case something goes wrong
PAUSE = 2  # seconds between two changes, because GitHub limits how fast they can be made


def gh(path, *options, body=None):
    r = subprocess.run(['gh', 'api', path, *options] + (['--input', '-'] if body else []), input=json.dumps(body) if body else None,
                       capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError((r.stderr.strip() or r.stdout.strip()).splitlines()[-1])
    return json.loads(r.stdout)


def existing(repository):
    """Return all issues with findings. If a finding is in several issues, the last one counts: an open one, or else the oldest."""
    pages = gh(f'repos/{repository}/issues?labels={LABEL}&state=all&per_page=100', '--paginate', '--slurp')
    out = []
    for issue in sorted((i for page in pages for i in page if 'pull_request' not in i), key=lambda i: (i['state'] == 'open', -i['number'])):
        findings = [key for m in MARKER.finditer(issue['body'] or '') for key in json.loads(m.group(1))]
        if findings:
            out.append({'number': issue['number'], 'url': issue['html_url'], 'state': issue['state'], 'findings': findings,
                        'title': issue['title'], 'text': issue['body']})
    return out


def digest(title, text):
    return hashlib.sha256(' '.join(f'{title} {text}'.split()).encode()).hexdigest()[:16]


def complete(title, text, findings):
    """Add the hidden parts to the text of an issue."""
    text = f'{text}\n\n<!-- field-check: {json.dumps(sorted(findings))} -->'
    return f'{text}\n<!-- field-check-text: {digest(title, text)} -->\n'


def edited(issue):
    """Whether somebody has changed the title or the text of an issue."""
    m = WRITTEN.search(issue['text'])
    return not m or m.group(1) != digest(issue['title'], WRITTEN.sub('', issue['text'], count=1))


def by_finding(issues):
    return {key: i for i in issues for key in i['findings']}


VALUE = {'set', 'add', 'change', 'create', 'key-change', 'import', 'ignore-change', 'update', 'reference', 'import-update'}


def signature(i):
    """What findings of the same cause have in common, apart from their fields and resources."""
    actions = [a.partition(':')[0] for a in i['actions']]
    if any(a in VALUE for a in actions):
        change = 'value'
    else:
        change = 'late' if all(a.endswith('-late') or a == 'change-late-element' for a in actions) else 'empty'
    if i['kind'] == 'other-changed':
        changed = sorted({a.partition(':')[2] for a in i['actions']})
        change = ' '.join(changed) if len(changed) < 4 else 'any'
    m = re.search(r'(\d{3}) [A-Z][A-Za-z ]+\. Response body: (.*)', i['example'].get('error') or '', re.S)
    return i['kind'], change, m.group(1) + re.sub(r'[0-9a-f-]{36}', '', m.group(2))[:150] if m else ''


def groups(results):
    """Put findings with the same signature that share a field or a resource together, because they usually have the same cause."""
    parent = {}

    def find(x):
        while parent.setdefault(x, x) != x:
            x = parent[x]
        return x
    for i in results.values():
        parent[find((signature(i), 'resource', i['resource']))] = find((signature(i), 'field', i['field']))
    out = collections.defaultdict(dict)
    for key, i in sorted(results.items()):
        out[find((signature(i), 'resource', i['resource']))][key] = i
    return sorted(out.values(), key=lambda g: min(g))


def names(items, many):
    items = sorted(set(items))
    if items == ['*']:
        return 'several fields'
    return f'`{items[0]}`' if len(items) == 1 else ' and '.join(f'`{x}`' for x in items) if len(items) == 2 else f'`{items[0]}` and {len(items) - 1} other {many}'


def heading(items, title):
    """The title of an issue."""
    fields = f"{names((i['field'] for i in items), 'fields')} of " if items[0]['field'] != '*' else ''
    return f"{fields}{names((i['resource'] for i in items), 'resources')}: {title(items[0]['kind'])}"


def plan(issues, results, examples, finished, title, body, again, update, version):
    """Return what has to be done with the issues: a list of new, reopened and closed ones with their texts.

    Only findings that were reproduced, which are the ones in examples, open an issue. finished(finding) returns why a finding doesn't
    need an issue any more, or None. title(kind), body(findings) and again(findings, edited) return the texts, and update(text) changes
    the versions in one.
    """
    actions = []
    found = by_finding(issues)
    for issue in issues:
        shown = [key for key in sorted(results) if key in examples and found.get(key) is issue]
        if issue['state'] == 'closed' and shown:
            by_hand = edited(issue)
            name = issue['title'] if by_hand else heading([results[key] for key in shown], title)
            actions.append({'action': 'reopened', 'issue': issue, 'text': again(shown, by_hand), 'title': name,
                            'body': update(issue['text']) if by_hand else complete(name, body(shown), issue['findings'])})
        if issue['state'] == 'open' and not any(key in results for key in issue['findings']):
            reasons = collections.defaultdict(list)
            for key in issue['findings']:
                reasons[finished(key)].append('`' + key.split(' ', 1)[1] + '`')
            if None not in reasons:
                text = next(iter(reasons)) if len(reasons) == 1 else '\n'.join(f"- {', '.join(fields)}: {reason}" for reason, fields in reasons.items())
                actions.append({'action': 'closed', 'issue': issue, 'text': f'{text}\n\n{version}'})
    for group in groups({k: i for k, i in results.items() if k in examples and k not in found}):
        name = heading(list(group.values()), title)
        actions.append({'action': 'new', 'findings': sorted(group), 'title': name, 'text': complete(name, body(sorted(group)), group)})
    return actions[:LIMIT]


def apply(repository, issues, actions):
    """Do what plan() returned, and update the list of issues."""
    if any(a['action'] == 'new' for a in actions):
        try:
            gh(f'repos/{repository}/labels', body={'name': LABEL, 'color': 'd4c5f9', 'description': 'Found by the field check'})
        except RuntimeError as e:
            if 'already_exists' not in str(e) and 'Validation Failed' not in str(e):
                raise
    for n, a in enumerate(actions):
        if n:
            time.sleep(PAUSE)
        if a['action'] == 'new':
            i = gh(f'repos/{repository}/issues', body={'title': a['title'], 'body': a['text'], 'labels': [LABEL]})
            issues.append({'number': i['number'], 'url': i['html_url'], 'state': 'open', 'findings': a['findings'], 'change': 'new'})
        else:
            issue, closed = a['issue'], a['action'] == 'closed'
            path = f"repos/{repository}/issues/{issue['number']}"
            gh(path + '/comments', body={'body': a['text']})
            gh(path, '--method', 'PATCH', body={'state': 'closed', 'state_reason': 'completed'} if closed else
               {'state': 'open', 'title': a['title'], 'body': a['body']})
            issue.update(state='closed' if closed else 'open', change=a['action'])


def preview(actions, failed):
    """Show what apply() would do. failed has the findings that couldn't be reproduced, with the reason."""
    out = ['# Preview of the issues', '', 'Nothing was created or changed. With `CREATE_ISSUES`, this run would do the following.', '']
    for action, what in (('new', 'Create {}'), ('reopened', 'Reopen {}, with a comment and an updated text'), ('closed', 'Close {}, with a comment')):
        some = [a for a in actions if a['action'] == action]
        if some:
            out += [f"## {what.format('one issue' if len(some) == 1 else f'{len(some)} issues')}", '']
        for n, a in enumerate(some, 1):
            head = f"{n}. {a['title']}" if action == 'new' else f"#{a['issue']['number']} {a.get('title', a['issue']['title'])}"
            text = f"**Comment:**\n\n{a['text'].strip()}\n\n**New text:**\n\n{a['body'].strip()}" if action == 'reopened' else a['text'].strip()
            out += [f"<details><summary>{re.sub('`([^`]*)`', r'<code>\1</code>', head)}</summary>", '', text, '', '</details>', '']
    if not actions:
        out = out[:2] + ['There is nothing to do.', '']
    if failed:
        out += [f'## No issue for {len(failed)} findings', '', 'They could not be reproduced with real Terraform, so they are only in the summary.', '',
                '| Finding | Reason |', '|---|---|']
        out += [f"| `{key}` | {' '.join(reason.split()).replace('|', chr(92) + '|')[:300]} |" for key, reason in sorted(failed.items())] + ['']
    return '\n'.join(out) + '\n'
