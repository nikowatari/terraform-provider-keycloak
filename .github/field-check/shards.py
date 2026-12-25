#!/usr/bin/env python3
"""Select what one shard has to do. Prints shell variables.

shards.py record <file with all test names> <shard> <number of shards> [regular expression]
    TESTS: the tests of this shard, for recording the configurations of all objects
shards.py check <corpus folder> <fields.jsonl> <shard> <number of shards> [other corpus folder]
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
    refers = collections.defaultdict(lambda: collections.defaultdict(set))  # the same for fields that refer to other objects
    for file in glob.glob(os.path.join(corpus, '*.jsonl')):
        resource = os.path.basename(file)[:-len('.jsonl')]
        sets = collections.defaultdict(set)
        objects = collections.defaultdict(list)
        for line in open(file):
            e = json.loads(line)
            if e['created']:
                objects[(e['test'], e['run'])].append(set(e['set'] or []))
                refers[resource][e['test']] |= set(e['refers'] or [])
        # the check uses the object that is created last, which can be any of them, so all of them should have the field
        for (test, _), some in objects.items():
            sets[test] |= set.intersection(*some)
        everywhere = set().union(*sets.values())
        for (test, _), some in objects.items():
            sets[test] |= set().union(*some) - everywhere
        for line in open(file):
            e = json.loads(line)
            if e['test'] in sets:
                # a field counts twice if the test also has another valid value for it, for example a second object that it can refer to
                sets[e['test']] |= {'change ' + path for path in e['changes'] or [] if path in sets[e['test']]}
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
        paths |= {'change ' + x for x in paths}
        left = {t: s & paths for t, s in tests[resource].items()}
        covered, picked = set(), []
        while left and len(picked) < 10:
            t = max(sorted(left), key=lambda t: (len(left[t] - covered), len(tests[resource][t])))
            if not left[t] - covered and len(picked) >= 3:
                break
            covered |= left.pop(t)
            picked.append(t)
        chosen |= set(picked)
        plan[resource] = {f: next((t for t in picked if prefix + f in tests[resource][t]), None) for prefix in ('', 'change ') for f in leaves[resource]
                          if any(prefix + f in tests[resource][t] for t in picked)}
        for f in leaves[resource]:
            # no test has the field, but the block that it belongs to should exist
            block = f.rpartition('.')[0]
            plan[resource].setdefault(f, next((t for t in picked if block and block in tests[resource][t]), picked[0]))
        # the check can add other settings by itself, but no references to objects that don't exist
        most = max(sorted(tests[resource]), key=lambda t: (len(refers[resource][t]), sum(not x.startswith('change ') for x in tests[resource][t]), t in picked))
        settings = max(sorted(tests[resource]), key=lambda t: (sum(not x.startswith('change ') for x in tests[resource][t]), t in picked))
        chosen |= {most, settings}
        plan[resource].update(all=most, most=settings if settings != most else None, few=next((t for t in picked if t != most), most))
    return {'ONLY': ' '.join(f'{r}:{i}/{n}' for _, r, i, n in mine), 'TESTS': '^(' + '|'.join(sorted(chosen)) + ')$',
            'PLAN': json.dumps(plan)}


for k, v in {'record': record, 'check': check}[sys.argv[1]](*sys.argv[2:]).items():
    print(f"{k}='{v}'")
