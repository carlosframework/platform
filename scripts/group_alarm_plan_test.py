"""Check alarm windows from `tofu test -json -verbose` mock-plan events.

Pass the ingress and parent module event files as arguments. This checks
complete minute buckets; it does not emulate CloudWatch's extra-data lookback.
"""
import json
from pathlib import Path
import sys


def alarm_at(alarm, samples, now):
    period = alarm['period']
    needed = alarm['datapoints_to_alarm']
    breaching = 0
    for ago in range(alarm['evaluation_periods']):
        values = samples.get(now - ago * period)
        if values is None:
            breach = alarm['treat_missing_data'] == 'breaching'
        else:
            value = {'Maximum': max, 'Minimum': min}[alarm['statistic']](values)
            if alarm['comparison_operator'] == 'GreaterThanThreshold':
                breach = value > alarm['threshold']
            else:
                assert alarm['comparison_operator'] == 'LessThanThreshold'
                breach = value < alarm['threshold']
        breaching += breach
    return breaching >= needed


def check_alarm(alarm):
    assert alarm['period'] == 60
    n = alarm['evaluation_periods']
    assert alarm['datapoints_to_alarm'] == n
    good = alarm['threshold']  # Equality must not breach either strict comparison.
    bad = good + (1 if alarm['comparison_operator'] == 'GreaterThanThreshold' else -1)
    now = 1800000000
    samples = {now - i * 60: [good] for i in range(n)}
    assert not alarm_at(alarm, samples, now), 'threshold equality breached'
    for minute in range(1, n + 1):
        now += 60
        samples[now] = [good, bad]  # Maximum/Minimum must include the worst box.
        assert alarm_at(alarm, samples, now) == (minute == n), 'wrong alarm window'
    now += 60
    samples[now] = [good]
    assert not alarm_at(alarm, samples, now), 'recovery did not clear the N/N window'
    assert alarm_at(alarm, {}, now) == (alarm['treat_missing_data'] == 'breaching'), 'wrong missing-data state'


def main(paths):
    seen = set()
    for path in paths:
        for line in Path(path).read_text().splitlines():
            event = json.loads(line)
            if event.get('@testrun') not in {'group_alarm_contract', 'termination_alarm_contract'}:
                continue
            plan = event.get('test_plan')
            if plan is None:
                continue
            for resource in plan['planned_values']['root_module']['resources']:
                if resource['type'] != 'aws_cloudwatch_metric_alarm':
                    continue
                alarm = resource['values']
                if alarm['metric_name'] not in {'UnHealthyHostCount', 'HealthyHostCount', 'ClockOffsetSeconds', 'Admitted', 'ApproximateAgeOfOldestMessage'}:
                    continue
                check_alarm(alarm)
                seen.add((event['@testrun'], resource['address']))
                print(resource['address'] + ': threshold, recovery, worst sample and missing data passed')
    assert len(seen) == 7, f'expected seven P3a alarm resources, checked {len(seen)}'


if __name__ == '__main__':
    main(sys.argv[1:])
