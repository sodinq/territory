# Compatibility policy

territory supports one minor version of skew between a control plane and the
agents and extensions that talk to it. The policy is enforced at the handshake
(`AgentService.Register` for agents, `Describe` for extensions), not by hoping
deployments run matching binaries.

## Control plane and agents

A control plane at `vX.Y` accepts agents at `vX.Y.*` and the previous release
`vX.(Y-1).*`. For 1.1 that window is:

| Control plane | Accepted agents | Refused example |
| --- | --- | --- |
| `v1.1.x` | `v1.0.x` (the previous release) and `v1.1.x` | `v0.3.9` (upgrade the node agent); `v1.2.0` (upgrade the control plane) |
| `v1.2.x` | `v1.1.x` (the previous release) and `v1.2.x` | `v1.0.9` (upgrade the node agent); `v1.3.0` (upgrade the control plane) |
| `v1.0.x` | `v0.3.x` (the previous release) and `v1.0.x` | `v0.2.0` (upgrade the node agent); `v1.1.0` (upgrade the control plane) |
| `v0.3.x` | `v0.2.x` and `v0.3.x` | `v1.0.0` (upgrade the control plane or run an agent in the window) |
| `v1.3.x` | `v1.2.x` (the previous release) and `v1.3.x` | `v1.1.9` (upgrade the node agent); `v1.4.0` (upgrade the control plane) |

A refused registration returns gRPC `FailedPrecondition` and the message names
the control plane version, the agent version, the accepted window and which
side to upgrade. An unparseable agent version is refused the same way with the
expected `vMAJOR.MINOR.PATCH` shape. The logic lives in one place,
`internal/compat.CheckAgent`, with a table test covering 1.0 accepting 0.3 and
1.0, refusing 0.2 and newer minors, and 0.3 refusing a 1.0 agent.

The upgrade order that follows from this is: upgrade agents first, then the
control plane (or keep control planes in the window), as described in
[the operations guide](../operations.md#rolling-upgrade).

## Extensions

The extension wire contract is `host_api_version = "v1"` in 1.0; extensions
built for 0.2 and 0.3 declare `v1` or omit the field and keep working against
a 1.0 control plane. `Describe` answers are checked with
`internal/compat.CheckHostAPI`: an omitted value or `v1` is accepted, any other
version is refused with a message naming the reported API and the supported
`v1`. The runtime and controller service contracts themselves are unchanged by
1.0; controller extensions gain optional `Read`/`List`/`Watch` RPCs gated by
new grants (`resources.read`, `resources.watch`), which older packages simply
do not request.

## What is not covered

- Two minors of skew are not supported; an older agent is refused rather than
  left to fail in surprising ways.
- A newer agent against an older control plane is refused; the control plane
  is never expected to understand a future protocol.
- API versions adopted the same one-minor idea: the deprecated `v1alpha1`
  view was removed in 1.1 as scheduled by 1.0; see
  [the HTTP API reference](../reference/http-api.md).
