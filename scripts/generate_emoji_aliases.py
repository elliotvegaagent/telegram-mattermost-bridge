#!/usr/bin/env python3
"""Regenerate factual shortcode/Unicode compatibility data from pinned sources."""
import json, re, urllib.request
from pathlib import Path
ROOT = Path(__file__).resolve().parents[1]
# Pinned below when first generated; update intentionally with API compatibility tests.
MM_REF = 'c740c122498a56b43fdcc84464f1b496c97ecc00'
RC_REF = '3.1.2'

def get(url):
    with urllib.request.urlopen(url, timeout=30) as f:
        return f.read().decode()

def normalized(code):
    return '-'.join(x.lower() for x in code.split('-') if x.lower() != 'fe0f')

def build(mm_ref=MM_REF):
    mm = get(f'https://raw.githubusercontent.com/mattermost/mattermost/{mm_ref}/server/public/model/emoji_data.go')
    rc = json.loads(get(f'https://raw.githubusercontent.com/joypixels/emojione/{RC_REF}/emoji.json'))
    groups = {}
    valid = re.compile(r'^[a-z0-9_+-]{1,64}$')
    for name, code in re.findall(r'"([^"\n]+)":\s+"([^"\n]+)"', mm):
        if valid.fullmatch(name):
            groups.setdefault(normalized(code), {'mattermost': [], 'rocketchat': []})['mattermost'].append(name)
    for value in rc.values():
        code = normalized(value['code_points']['fully_qualified'])
        names = [value['shortname'], *value['shortname_alternates']]
        if code in groups:
            groups[code]['rocketchat'] += [n.strip(':') for n in names if valid.fullmatch(n.strip(':'))]
    result = []
    for code, item in sorted(groups.items()):
        if not item['mattermost'] or not item['rocketchat']:
            continue
        for key in item:
            item[key] = sorted(set(item[key]), key=lambda n: (len(n), n))
        result.append({'unicode': ''.join(chr(int(c, 16)) for c in code.split('-')), **item})
    (ROOT / 'internal/emojibridge/standards.json').write_text(json.dumps(result, ensure_ascii=False, separators=(',', ':')) + '\n')
    print(f'{len(result)} standard emoji groups')

if __name__ == '__main__':
    build()
