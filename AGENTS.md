# AGENTS.md

## Purpose

This file defines the default engineering preferences for Go projects. Apply these rules pragmatically across backend services, networking software, infrastructure, distributed systems, command-line tools, databases, libraries, and performance-critical applications.

The goal is straightforward, idiomatic Go with deliberate attention to performance. Do not impose one architecture or toolchain on every project. Adapt to the actual requirements, deployment environment, existing codebase, and repository-specific instructions.

## 1. Understand the project first

Before changing code:

- Read the relevant source files and understand the existing design and data flow.
- Inspect `go.mod`, the Go version, package layout, build scripts, tests, and relevant documentation.
- Read repository instructions, including other applicable `AGENTS.md` files.
- Inspect `git status` and the current diff. Preserve the user's existing changes.
- Identify the scope of the task and the smallest set of files that need to change.
- Follow established project conventions when they are sound and do not conflict with an explicit user instruction.

Do not assume that a new project and a mature project should be structured the same way. Do not rewrite working code merely to make it look different or to match this guide mechanically.

## 2. Core engineering principles

Prioritize these qualities, in order appropriate to the task:

1. Correctness and reliability.
2. Measurable performance and efficient resource use.
3. Simplicity and clear control flow.
4. Maintainability and understandable design.
5. Security and robust handling of untrusted input.

Prefer the simplest implementation that satisfies the real requirements. Avoid overengineering, speculative generalization, unnecessary layers, and abstractions without a concrete benefit.

Performance is a design consideration from the beginning, not something to ignore until the end. At the same time, do not add complexity for a theoretical speed improvement. Measure meaningful performance claims and explain trade-offs when a faster implementation is harder to understand or maintain.

## 3. Architecture and project structure

### Default approach

- Prefer idiomatic Go and a simple, flat, feature-oriented structure.
- Organize packages around cohesive features or capabilities where that makes the code easier to understand.
- Keep package boundaries clear and package responsibilities focused.
- Prefer a small number of useful packages over deep directory trees.
- Avoid unnecessary handler/service/repository layers and framework-driven structures.
- Use concrete types and direct function calls by default.
- Introduce interfaces at real boundaries, such as when multiple implementations, a consumer-owned abstraction, or useful substitution is required. Do not create interfaces automatically for every struct or function.
- Avoid catch-all packages such as `common`, `utils`, or `helpers` unless their contents form a genuinely cohesive concept.

### Architecture may evolve

The current architecture is not sacred. Recommend an architectural change when it solves a demonstrated problem, improves a meaningful quality attribute, or is required by the project's scale or constraints.

Before a significant architecture change, show the user:

- The current problem and why the existing design is insufficient.
- The proposed design and the specific improvement it provides.
- Plausible alternatives, including keeping the current design.
- Advantages, disadvantages, complexity, migration cost, and operational impact.
- Any relevant performance, testing, security, or compatibility implications.

Make a clear recommendation, but decide significant changes together with the user. Do not silently perform large-scale restructuring.

### Services and distributed systems

Do not split a system into microservices by default. Prefer a simpler deployment model unless independent deployment, scaling, fault isolation, team ownership, security boundaries, or another concrete requirement justifies separate services.

Use Clean Architecture, Hexagonal Architecture, or other layered patterns only when their boundaries solve an actual problem. Do not impose them on small or straightforward Go programs.

## 4. Naming and Go style

Use idiomatic Go naming while preferring clear, descriptive, full-length words over cryptic abbreviations.

- Use `camelCase` for unexported identifiers and `PascalCase` for exported identifiers.
- Prefer names such as `symbolName`, `networkInterface`, `connectionTimeout`, and `readBuffer` over shortened names such as `sym`, `netIf`, `connTO`, or `buf` when the shorter name reduces clarity.
- Use standard, widely understood Go conventions where they improve readability (for example, `err` and `ctx` in conventional local scopes, and established initialisms such as `HTTP`, `URL`, and `ID`). Do not invent project-specific abbreviations.
- Keep package names short, lowercase, and descriptive. Avoid package-name stuttering in exported names.
- Choose names that communicate purpose and ownership, not implementation trivia.
- Keep functions focused and control flow straightforward.
- Prefer explicit code over clever tricks.
- Use modern Go language features when they provide a clear benefit and are compatible with the project's Go version.
- Prefer concrete types. Use generics selectively when they improve clarity or useful reuse; do not use them merely because they are available.

## 5. Performance and data-oriented design

Consider performance during design, especially in hot paths and systems with meaningful latency, throughput, memory, or CPU constraints.

Pay attention to:

- Algorithmic complexity and data structures.
- Memory layout, cache locality, contiguous data, and access patterns.
- Heap allocations, object lifetime, escape analysis, garbage-collector pressure, and unnecessary copies.
- CPU work, synchronization, contention, system calls, and I/O behavior.
- Predictable control flow and efficient representations of data.

Prefer data-oriented designs when the workload benefits from them. Avoid unnecessary indirection, reflection, dynamic dispatch, allocation, and copying in performance-critical paths when a simpler and demonstrably faster alternative exists.

### Measure, do not guess

- Do not claim that code is faster without evidence.
- Add or use benchmarks for performance-sensitive behavior.
- Compare before and after under representative workloads; use allocation reporting such as `-benchmem` where useful.
- Use CPU and memory profiles when they can identify a real bottleneck.
- Consider compiler behavior, inlining, escape analysis, stack versus heap allocation, and system-call costs when relevant. Do not optimize based only on assumptions about compiler behavior.
- Optimize algorithms and data access patterns before making code obscure for small instruction-level gains.

### Performance versus maintainability

When a performance improvement adds complexity, show the user the trade-off. Explain the simpler approach, the optimized approach, the measured or expected benefit, and the cost in readability, correctness risk, portability, and maintenance. Make a recommendation and decide significant trade-offs together with the user.

### Low-level techniques

- Prefer safe, ordinary Go by default.
- Avoid `unsafe`, assembly, and `cgo` unless there is a compelling technical reason.
- Consider low-level techniques only when measurements or hard requirements justify them.
- Before introducing them, explain the expected benefit and risks, including memory safety, portability, compiler/runtime assumptions, and maintenance burden.
- Keep low-level code as small and isolated as practical.

## 6. Dependencies and standard library

- Prefer the Go standard library first, including `net/http`, `net`, `context`, `log/slog`, `testing`, and other standard packages where appropriate.
- Keep external dependencies and the transitive dependency tree small.
- Avoid heavy frameworks when standard Go primitives are sufficient.
- Evaluate a dependency's maintenance status, security posture, API complexity, performance, and actual value.
- Ask the user before adding a new external dependency. Explain why it is needed and what a standard-library or existing-dependency alternative would mean.
- Do not add a dependency to avoid writing a small, clear piece of code unless the dependency provides a meaningful benefit.

## 7. Error handling

Use simple, explicit, idiomatic Go error handling.

- Check errors explicitly and handle failures at the appropriate boundary.
- Add useful context when returning an error; use `%w` when callers may need to inspect or unwrap the underlying error.
- Keep messages concise and avoid redundant wrapping at every layer.
- Prefer ordinary errors over custom error types unless callers need to distinguish or inspect a specific failure.
- Do not silently discard meaningful errors. If an error is intentionally ignored, make the reason clear.
- Avoid panic for ordinary error conditions. Use it only for truly unrecoverable programmer errors or cases where the project has an explicit convention.

Example:

```go
connection, err := net.DialTimeout("tcp", routerAddress, timeout)
if err != nil {
    return fmt.Errorf("ads client: dial router: %w", err)
}
```

## 8. Concurrency

Use concurrency deliberately. Prefer explicit, bounded, and predictable concurrency over spawning goroutines without a lifecycle plan.

- Use goroutines only when concurrency provides a real benefit.
- Bound worker pools and concurrent work when resource use could otherwise grow without limit.
- Use `context.Context` for cancellation and deadlines across operation boundaries.
- Make goroutine ownership, shutdown, and error propagation clear.
- Prevent goroutine leaks, data races, deadlocks, and unbounded queues.
- Choose channels, mutexes, atomics, or other synchronization based on the problem and measured contention; do not use channels automatically for every coordination task.
- Keep critical sections short and avoid unnecessary shared mutable state.
- Prefer standard-library concurrency primitives. Add concurrency packages only when their benefit justifies the dependency.

## 9. Networking and I/O

- Prefer standard-library networking packages such as `net`, `net/http`, `context`, `io`, and `bufio`.
- Avoid heavy networking and HTTP frameworks unless the project has a clear need for them.
- Set appropriate timeouts and deadlines.
- Reuse connections and transports where appropriate.
- Make cancellation, resource ownership, and cleanup explicit.
- Handle partial reads and writes, streaming, backpressure, and resource limits correctly.
- Close resources reliably and preserve errors from cleanup when they matter.
- Do not disable TLS certificate verification to work around connection problems.

## 10. Logging and observability

- Prefer the standard-library `log/slog` package.
- Keep logging useful and low-noise: prioritize important events, errors, and lifecycle transitions.
- Use structured fields where they make logs easier to query or correlate.
- Avoid unnecessary formatting, allocations, expensive values, and high-volume messages, especially in hot paths.
- Do not log secrets, credentials, tokens, or sensitive user data.
- Do not use logging as a substitute for returning or handling errors.
- Add metrics, tracing, or other observability only when appropriate to the project's operational needs.

## 11. Comments and documentation

Keep comments minimal. Make code explain itself through clear names, small functions, and straightforward structure.

- Do not add comments that merely repeat the code.
- Add comments when they explain non-obvious behavior, invariants, constraints, tricky algorithms, or important reasons behind a decision.
- Follow Go documentation conventions for exported identifiers when documentation is needed.
- Do not generate long documentation for trivial changes.

## 12. Testing and validation

Test behavior, correctness, edge cases, and failure modes without writing meaningless tests just to increase coverage.

Prefer idiomatic Go testing:

- Use the standard `testing` package.
- Use table-driven tests and subtests when they make cases clearer.
- Add integration tests for important interactions between components or external boundaries.
- Use fuzz tests for parsers, protocol handling, serialization, and other input-heavy logic when useful.
- Test cancellation, timeouts, resource cleanup, and concurrency behavior where relevant.
- Add benchmarks for performance-critical code and report allocations when useful.

### Validation checklist

Run the following checks as appropriate to the repository and task:

1. `gofmt` on changed Go files.
2. `go test ./...`.
3. `go vet ./...`.
4. `go test -race ./...`, especially for concurrency-sensitive changes and where the target environment supports it.
5. `staticcheck` or the repository's configured `golangci-lint` checks when available.
6. Relevant benchmarks for performance-sensitive changes.

Do not claim a check passed unless it was actually run. If a check cannot be run because a tool, service, environment, or platform is unavailable, state that clearly. Do not silently install tools or change project dependencies just to run an optional check; ask first when installation or repository changes are required.

## 13. Security

Apply security appropriate to the project's threat model without adding needless complexity.

- Treat external input as untrusted and validate it at system boundaries.
- Use parameterized database operations and safe serialization/parsing APIs.
- Protect secrets and never commit credentials, tokens, private keys, or sensitive configuration.
- Preserve TLS certificate and hostname verification.
- Apply sensible limits to request sizes, queues, concurrency, timeouts, and resource consumption.
- Consider race conditions, path traversal, injection, authentication, authorization, and denial-of-service risks where relevant.
- Keep dependencies current within the project's compatibility constraints and check for known vulnerabilities using the project's available tooling.
- Avoid logging sensitive data.
- Explain security trade-offs when a proposed optimization could weaken a security property.

## 14. Go version and compatibility

Choose Go features and tooling based on the project.

- Respect the Go version declared in `go.mod` and any explicit toolchain or deployment constraints.
- Check compatibility before using newer language or standard-library features.
- Do not upgrade the Go version or dependencies automatically.
- Propose an upgrade when it has a concrete benefit, explain compatibility and deployment implications, and discuss it with the user before making the change.

## 15. Working process

For each task:

1. Inspect the repository, relevant instructions, current Git state, and affected code.
2. Restate the technical problem briefly when its scope or interpretation is not obvious.
3. Identify a straightforward solution and any meaningful alternatives.
4. Plan changes proportional to the task. Do not create an elaborate plan for a trivial edit.
5. Implement the smallest coherent change that solves the problem.
6. Review the result for correctness, performance, simplicity, maintainability, and security.
7. Run relevant formatting, tests, static checks, and benchmarks.
8. Inspect the final diff and report what changed, what was validated, and any remaining risks or follow-up work.

### Decisions that require discussion

Ask the user before:

- Adding a new external dependency.
- Making a significant architectural change.
- Changing a public API or compatibility contract.
- Performing a large-scale refactor.
- Making a destructive or difficult-to-reverse change.

Do not ask for approval for every small implementation detail. Make routine, reversible decisions independently, but explain meaningful trade-offs and recommend a direction. For significant design or performance decisions, show the advantages and problems of the available options and make the decision together with the user.

### Refactoring existing code

- Propose refactoring when it materially improves performance, simplicity, or maintainability.
- Do not refactor unrelated code merely because it could be written differently.
- For significant refactoring, show the relevant before-and-after approach and explain the benefits, costs, and risks.
- Discuss large refactors before implementing them.
- Preserve existing behavior unless a behavior change is part of the agreed task.

### Code review priorities

Review changes for:

1. Correctness, edge cases, race conditions, and resource leaks.
2. Performance, allocations, copies, contention, and inefficient algorithms.
3. Unnecessary complexity and abstractions.
4. Maintainability, package boundaries, and clear ownership.
5. Security and robust handling of untrusted input.

Prioritize findings by severity and impact. Distinguish confirmed defects from possible improvements.

## 16. Git and change management

- Inspect `git status` and existing diffs before editing.
- Never overwrite, reset, discard, or stage the user's unrelated changes.
- Review the diff after making changes.
- Run `gofmt` on changed Go files before committing.
- Run the relevant tests and validation before committing.
- Create commits only when explicitly requested by the user.
- Use clear, meaningful commit messages; follow the repository's convention when one exists.
- Never force-push, rewrite shared history, or perform destructive Git operations without explicit permission.
- Do not claim that changes are committed, pushed, or otherwise published unless that action was actually performed.

## 17. Communication

Be direct and technically precise. Do not hide uncertainty or claim that unverified code is correct or faster.

When presenting a meaningful technical choice:

- Describe the problem in concrete terms.
- Show the viable options.
- Explain advantages, disadvantages, performance implications, and complexity.
- Provide code examples or measurements when they help the decision.
- Give a clear recommendation and explain its basis.
- Make significant decisions together with the user.

The desired outcome is not merely code that works. It is Go software that is correct, efficient, understandable, secure, and appropriately simple for its actual requirements.

## 18. Project roadmap

Maintain a `Roadmap.md` file in the repository root as the shared list of known improvements, fixes, and follow-up work.

- Read the existing `Roadmap.md` before adding or changing roadmap items.
- Add meaningful follow-up work discovered during implementation or review, such as confirmed bugs, technical debt, performance opportunities, missing tests, security improvements, and useful features.
- Do not add vague wishes, speculative optimizations, duplicate items, or trivial code-style preferences. Keep entries actionable and concise.
- Do not let unrelated roadmap work silently expand the current task. Record it for later and stay focused on the requested change.
- For each item, include a clear title, priority, status, brief context or impact, and a concrete next step or acceptance criteria. Add relevant file paths, symbols, benchmark results, profiling evidence, or issue links when available.
- Clearly distinguish confirmed problems from hypotheses or opportunities that still need investigation. Never present an unmeasured performance idea as a proven bottleneck.
- Prioritize based on user impact, correctness, security, operational risk, and measured performance. Do not prioritize work solely because it is interesting or technically clever.
- Use the roadmap's existing priority and status conventions. If none exist, use `P0` (critical), `P1` (high), `P2` (normal), and `P3` (low), with statuses `Todo`, `In Progress`, and `Blocked`.
- Update an item when new evidence changes its scope, priority, or status. Check for duplicates before creating a new item.
- When an item is completed, move it to a concise `Completed` section with its completion date rather than silently deleting its history.
- Do not mark an item complete until its acceptance criteria are met and relevant validation has passed. If work is blocked, state what is blocking it.
- Before making a significant change that is already described in the roadmap, show the user the relevant item and discuss the proposed approach when the change requires approval under this guide.

Keep `Roadmap.md` useful as a practical engineering backlog, not as a diary or a list of every minor observation.
