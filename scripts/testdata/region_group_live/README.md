Sanitized responses from live dev, 2026-11-05.

Keep these fixtures byte-faithful in shape: keys, value types, casing, nesting
and ordering. Deployment facts use neutral placeholders. Tests load a fixture,
then override the state fields they drive.

The captured activities contain launches only. Standby wording is tested
separately against AWS documentation. The root status frame has an absent permit;
no prepare, present-permit or fault-harness status response was captured.

`describe-instances.json` is a reduced, sanitized response form from the AWS
CLI DescribeInstances example, not a live dev capture. It retains the reservation,
owner, instance ID and state nesting used by the closure check. Tests change
the state or remove reservations to exercise termination and absence.
Source: [https://docs.aws.amazon.com/cli/latest/reference/ec2/describe-instances.html](https://docs.aws.amazon.com/cli/latest/reference/ec2/describe-instances.html).
