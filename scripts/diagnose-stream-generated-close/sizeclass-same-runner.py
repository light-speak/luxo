"""Authenticate the shared route identity after the four independent archives."""
import json
from pathlib import Path

root = Path(__file__).resolve().parents[2]
name = 'stream-generated-close-sizeclass-4a34073'
mode_pairs = {(mode, comparison): f'{name}-{mode}-{comparison}'
              for mode in ('stock', 'probe') for comparison in ('ac6', 'c5c6')}
summaries = {key: json.loads((root / '.tmp' / f'{prefix}-summary.json').read_text())
             for key,prefix in mode_pairs.items()}
def require(condition):
    if not condition:
        raise ValueError('wrong stock/probe runner binding')


stock = summaries['stock','ac6']
require(all(data['event'] == stock['event'] and
            (data['baseRevision'], data['candidateTree']) == (stock['baseRevision'], stock['candidateTree'])
            and data['wholeReleaseAcceptance'] is False and data['allocationProbeMode'] == mode
            for (mode,_),data in summaries.items()))
slots = {key: {item['route']['slot']:item for item in doc['slots']} for key,doc in summaries.items()}
require(all(set(mapping) == set(range(1,7)) for mapping in slots.values()))
verified = []
for slot in range(1,7):
    routes = [item[slot]['route'] for item in slots.values()]
    require(all(route == routes[0] for route in routes))
    if not routes[0]['groups']:
        continue
    data={f'{mode}-{pair}':mapping[slot] for (mode,pair),mapping in slots.items()}
    verified.append({'route':routes[0], 'artifacts':{k:v['artifact'] for k,v in data.items()},
                     'intactComparisons':{k:'codes' in v['groups'].get('close',{}) for k,v in data.items()}})
with (root/'.tmp'/f'{name}-routing-summary.json').open('x') as dst:
    print(json.dumps({'event':stock['event'],'routingOnly':True,'matchedQualifiedRunners':verified},indent=2),file=dst)
require(any(all(s['intactComparisons'].values()) for s in verified))
