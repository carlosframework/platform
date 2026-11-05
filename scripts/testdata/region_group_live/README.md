Sanitized responses from live dev, 2026-11-05.

Keep these fixtures byte-faithful in shape: keys, value types, casing, nesting
and ordering. Deployment facts use neutral placeholders. Tests load a fixture,
then override the state fields they drive.

The captured activities contain launches only. Standby wording is tested
separately against AWS documentation. The root status frame has an absent permit;
no prepare, present-permit or fault-harness status response was captured.
