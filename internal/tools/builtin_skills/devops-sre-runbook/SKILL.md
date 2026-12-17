---
name: devops-sre-runbook
description: Troubleshoot service incidents by anchoring on the service topology, gathering node-level evidence, and choosing the smallest safe mitigation.
---
# DevOps SRE Runbook

Use for production or staging incidents, failing health checks, latency spikes, or infrastructure troubleshooting where a wrong action can widen the outage.

## Procedure
1. Anchor the topology first: draw the affected request path from entry/load balancer to service, queue/cache, datastore, and external dependencies. Name the failing node, its upstream callers, downstream dependencies, and the blast radius.
2. Check the service's declared runbook and dashboards before running ad-hoc commands. Prefer the documented health endpoint, metrics, logs, and traces for each node.
3. Collect evidence per node with timestamps: error rate and latency metrics, recent deploys/config changes, saturation signals (CPU, memory, disk, connections), dependency health, and certificate/credential expiry. Correlate the first anomalous signal with the failure timeline.
4. Walk the topology in order to separate symptom from root cause: upstream traffic surge, downstream dependency failure/timeout, configuration or secret drift, resource exhaustion, deployment regression, retry/timeout amplification.
5. Choose the least-blast-radius mitigation supported by the evidence: traffic drain or failover, feature flag off, scale out, rollback to the last known good revision, or targeted restart. Record the pre-change health signal and the rollback command before acting.
6. Verify recovery against objective signals (error rate, latency, queue depth, successful probes), not a single green check. If the mitigation did not move the signal, stop and revisit the topology hypothesis.
7. Hand off with a concise timeline, actions taken with results, current health, and follow-up items with owners.

## Guardrails
- Do not restart, delete, or fail over nodes without evidence that points to that node.
- Do not run destructive cleanup commands or change production config from a guess.
- Redact secrets, tokens, customer data, and internal addresses in reports and logs.
- Escalate when the blast radius or required action exceeds the current runbook and approvals.
