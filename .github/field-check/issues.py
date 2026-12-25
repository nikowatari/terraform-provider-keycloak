"""Create an issue for findings that don't have one yet. report.py uses this with --issues <owner/repository>.

Every issue contains a hidden list of its findings. A finding that is in the list of any issue, open or closed, doesn't get
another one, so it doesn't matter how often this runs, or if the title or the text of an issue is changed.
"""
import collections
import json
import re
import subprocess
import time

LABEL = 'field-check'
MARKER = re.compile(r'<!-- field-check: (\[.*?\]) -->', re.S)
LIMIT = 100  # new issues per run, in case something goes wrong
PAUSE = 2  # seconds between two issues, because GitHub limits how fast they can be created


def gh(path, *options, body=None):
    r = subprocess.run(['gh', 'api', path, *options] + (['--input', '-'] if body else []), input=json.dumps(body) if body else None,
                       capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError((r.stderr.strip() or r.stdout.strip()).splitlines()[-1])
    return json.loads(r.stdout)


def existing(repository):
    """Return the issue of each finding that has one."""
    found = {}
    pages = gh(f'repos/{repository}/issues?labels={LABEL}&state=all&per_page=100', '--paginate', '--slurp')
    for issue in sorted((i for page in pages for i in page if 'pull_request' not in i), key=lambda i: (i['state'] == 'open', -i['number'])):
        for m in MARKER.finditer(issue['body'] or ''):
            for key in json.loads(m.group(1)):
                found[key] = {'number': issue['number'], 'url': issue['html_url'], 'state': issue['state']}
    return found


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


def link(repository, results, title, text):
    """Create the missing issues, and return the issue of each finding. title and text describe the kind and the findings of an issue."""
    found = existing(repository)
    missing = groups({k: i for k, i in results.items() if k not in found})
    if missing:
        try:
            gh(f'repos/{repository}/labels', body={'name': LABEL, 'color': 'd4c5f9', 'description': 'Found by the field check'})
        except RuntimeError as e:
            if 'already_exists' not in str(e) and 'Validation Failed' not in str(e):
                raise
    for n, group in enumerate(missing[:LIMIT]):
        if n:
            time.sleep(PAUSE)
        items = list(group.values())
        issue = gh(f'repos/{repository}/issues', body={
            'title': f"{title(items[0]['kind'])}: {names((i['field'] for i in items), 'fields')} of {names((i['resource'] for i in items), 'resources')}",
            'body': f'{text(group)}\n\n<!-- field-check: {json.dumps(sorted(group))} -->\n', 'labels': [LABEL]})
        found.update({key: {'number': issue['number'], 'url': issue['html_url'], 'state': 'open', 'new': True} for key in group})
    return found
