---
name: incident-postmortem
description: Write a blameless postmortem with a timeline, root cause, and concrete follow-ups.
---
# Incident Postmortem

Use after an outage, data loss, security event, or severe regression.

## Procedure
1. Gather facts: start/end time, affected users/systems, detection method, severity.
2. Build a timestamped timeline from logs, deploy records, and messages. Mark the detecting event and the mitigating action.
3. Distinguish trigger, root cause, and contributing factors. Avoid "human error" as a root cause; find the missing guardrail.
4. Quantify impact: duration, requests/rows affected, data loss, cost.
5. List what went well (detection, rollback, communication) as briefly as what went wrong.
6. Write follow-ups with an owner, a due date, and a verifiable completion condition. Separate immediate mitigations from systemic fixes.
7. Redact secrets, customer data, and personal information.
8. Share the draft for factual review before publishing.

## Do not
- Do not assign blame to individuals.
- Do not close an action item without a test or monitoring check that proves it is done.
