#!/usr/bin/env python3
"""Select what one shard has to do. Prints shell variables.

select.py record <file with all test names> <shard> <number of shards> [regular expression]
    TESTS: the tests of this shard, for recording the configurations of all objects
select.py check <corpus folder> <fields.jsonl> <shard> <number of shards> [other corpus folder]
    ONLY:  the resources and parts of their fields that this shard checks
    TESTS: a few tests that create objects with these fields
    PLAN:  which test checks which field, as JSON
    Resources in the other corpus are left out, because they are checked on another server.
"""
import collections
import glob
import json
import os
import re
import sys

PART = 40  # fields of one resource that are checked together


def record(names, shard, count, pattern='.'):
    tests = sorted(x.strip() for x in open(names) if re.match(r'TestAcc\w+$', x) and re.search(pattern, x))
    return {'TESTS': '^(' + '|'.join(tests[int(shard) - 1::int(count)]) + ')$'}


def check(corpus, fields, shard, count, other=''):
    leaves = collections.defaultdict(list)
    for line in open(fields):
        f = json.loads(line)
        leaves[f['resource']].append(f['field'])
    units = []  # (cost, resource, part, parts)
    tests = {}  # resource -> test -> fields that have a value
    for file in glob.glob(os.path.join(corpus, '*.jsonl')):
        resource = os.path.basename(file)[:-len('.jsonl')]
        sets = collections.defaultdict(set)
        runs = collections.defaultdict(set)
        for line in open(file):
            e = json.loads(line)
            if e['created']:
                for path in e['set'] or []:
                    # a field that is set in two objects of a test counts twice, because it can refer to two other objects there
                    if path in runs[(e['test'], e['run'])]:
                        sets[e['test']].add('pair ' + path)
                    runs[(e['test'], e['run'])].add(path)
                    sets[e['test']].add(path)
        if not sets or resource not in leaves or (other and os.path.exists(os.path.join(other, os.path.basename(file)))):
            continue
        tests[resource] = sets
        n = len(leaves[resource])
        parts = -(-n // PART)
        # creating a realm is slow
        cost = (n / parts + 8) * (2 if resource == 'keycloak_realm' else 1)
        units += [(cost, resource, i, parts) for i in range(parts)]
    bins = [[0, []] for _ in range(int(count))]
    for u in sorted(units, key=lambda u: (-u[0], u[1], u[2])):
        b = min(bins, key=lambda b: b[0])
        b[0] += u[0]
        b[1].append(u)
    chosen, plan = set(), {}
    mine = bins[int(shard) - 1][1]
    for _, resource, part, parts in mine:
        paths = set(leaves[resource][part::parts])
        paths |= {'pair ' + x for x in paths}
        left = {t: s & paths for t, s in tests[resource].items() if not t.startswith('TestAccFieldCheckExtra')}
        covered, picked = set(), []
        while left and len(picked) < 10:
            t = max(sorted(left), key=lambda t: (len(left[t] - covered), len(tests[resource][t])))
            if not left[t] - covered and len(picked) >= 3:
                break
            covered |= left.pop(t)
            picked.append(t)
        # objects for bugs that need certain settings
        chosen |= set(picked)
        if part == 0 and resource != 'keycloak_realm':
            chosen |= {t for t in tests[resource] if t.startswith('TestAccFieldCheckExtra')}
        plan[resource] = {f: next((t for t in picked if prefix + f in tests[resource][t]), None) for prefix in ('', 'pair ') for f in leaves[resource]
                          if any(prefix + f in tests[resource][t] for t in picked)}
        for f in leaves[resource]:
            plan[resource].setdefault(f, picked[0])
        # the first test has the most settings
        plan[resource].update(all=picked[0], few=picked[min(1, len(picked) - 1)])
    return {'ONLY': ' '.join(f'{r}:{i}/{n}' for _, r, i, n in mine), 'TESTS': '^(' + '|'.join(sorted(chosen)) + ')$',
            'PLAN': json.dumps(plan)}


for k, v in {'record': record, 'check': check}[sys.argv[1]](*sys.argv[2:]).items():
    print(f"{k}='{v}'")
