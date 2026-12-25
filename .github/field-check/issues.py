"""Keep an issue for each finding. report.py uses this with --issues <owner/repository>.

Every issue contains a hidden list of its findings:

- A finding that isn't in the list of any issue, open or closed, gets a new one. So it doesn't matter how often this runs, or if the
  title or the text of an issue is changed.
- If a finding of a closed issue is found again, the issue is reopened.
- If all findings of an open issue are finished, the issue is closed.

Whenever an issue is reopened or closed, a comment says why.
"""
import collections
import json
import re
import subprocess
import time

LABEL = 'field-check'
MARKER = re.compile(r'<!-- field-check: (\[.*?\]) -->', re.S)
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
            out.append({'number': issue['number'], 'url': issue['html_url'], 'state': issue['state'], 'findings': findings})
    return out


def by_finding(issues):
    return {key: i for i in issues for key in i['findings']}


def groups(results):
    """Put findings of the same kind that share a field or a resource together, because they usually have the same cause."""
    parent = {}

    def find(x):
        while parent.setdefault(x, x) != x:
            x = parent[x]
        return x
    for i in results.values():
        parent[find((i['kind'], 'resource', i['resource']))] = find((i['kind'], 'field', i['field']))
    out = collections.defaultdict(dict)
    for key, i in sorted(results.items()):
        out[find((i['kind'], 'resource', i['resource']))][key] = i
    return sorted(out.values(), key=lambda g: min(g))


def names(items, many):
    items = sorted(set(items))
    if items == ['*']:
        return 'several fields'
    return f'`{items[0]}`' if len(items) == 1 else ' and '.join(f'`{x}`' for x in items) if len(items) == 2 else f'`{items[0]}` and {len(items) - 1} other {many}'


def plan(issues, results, finished, title, table, about):
    """Return what has to be done with the issues: a list of new, reopened and closed ones with their texts.

    finished(finding) returns why a finding doesn't need an issue any more, or None. title(kind) and table(findings) return the texts.
    """
    actions = []
    found = by_finding(issues)
    for issue in issues:
        again = {key: i for key, i in results.items() if key in found and found[key] is issue}
        if issue['state'] == 'closed' and again:
            actions.append({'action': 'reopened', 'issue': issue, 'text': 'The field check found this again, so the issue is open again.\n\n'
                            f'{table(again)}\n\n{about}\n\nIf this is expected behavior, add a rule to `accepted.json`. Then the check closes the issue, and it stays closed.'})
        if issue['state'] == 'open' and not any(key in results for key in issue['findings']):
            reasons = collections.defaultdict(list)
            for key in issue['findings']:
                reasons[finished(key)].append('`' + key.split(' ', 1)[1] + '`')
            if None not in reasons:
                text = next(iter(reasons)) if len(reasons) == 1 else '\n'.join(f"- {', '.join(fields)}: {reason}" for reason, fields in reasons.items())
                actions.append({'action': 'closed', 'issue': issue, 'text': f'{text}\n\n{about}'})
    for group in groups({k: i for k, i in results.items() if k not in found}):
        items = list(group.values())
        actions.append({
            'action': 'new', 'findings': sorted(group),
            'title': f"{title(items[0]['kind'])}: {names((i['field'] for i in items), 'fields')} of {names((i['resource'] for i in items), 'resources')}",
            'text': f'{table(group)}\n\n{about}\n\n<!-- field-check: {json.dumps(sorted(group))} -->\n'})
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
            gh(path, '--method', 'PATCH', body={'state': 'closed', 'state_reason': 'completed'} if closed else {'state': 'open'})
            issue.update(state='closed' if closed else 'open', change=a['action'])


def preview(actions):
    """Show what apply() would do."""
    out = ['# Preview of the issues', '', 'Nothing was created or changed. With `CREATE_ISSUES`, this run would do the following.', '']
    for action, what in (('new', 'Create {}'), ('reopened', 'Reopen {}, with a comment'), ('closed', 'Close {}, with a comment')):
        some = [a for a in actions if a['action'] == action]
        if some:
            out += [f"## {what.format('one issue' if len(some) == 1 else f'{len(some)} issues')}", '']
        for n, a in enumerate(some, 1):
            head = f"{n}. {a['title']}" if action == 'new' else f"#{a['issue']['number']}"
            out += [f"<details><summary>{re.sub('`([^`]*)`', r'<code>\1</code>', head)}</summary>", '', a['text'].strip(), '', '</details>', '']
    return '\n'.join(out if actions else out[:2] + ['There is nothing to do.', '']) + '\n'
