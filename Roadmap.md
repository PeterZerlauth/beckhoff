# Roadmap

This file tracks meaningful improvements, fixes, and follow-up work for this project. Keep entries actionable, concise, and grounded in the codebase. Do not add speculative work or duplicate existing items.

## Priority levels

- **P0 — Critical:** Active correctness, security, data-loss, or production issue requiring immediate attention.
- **P1 — High:** Significant reliability, security, performance, or user-impacting improvement.
- **P2 — Normal:** Useful improvement or fix that should be addressed in normal development.
- **P3 — Low:** Nice-to-have improvement with limited impact.

## Status values

- `Todo` — identified and ready to be considered.
- `In Progress` — currently being worked on.
- `Blocked` — cannot proceed until a dependency or decision is resolved.

## Now

<!-- Put the highest-priority active items here. -->

_No items recorded yet._

## Next

<!-- Put accepted work that should follow the current priorities here. -->

- `Todo`
    All integrateion tests against c++ https://github.com/beckhoff/ads
    and c# aganinst https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads, do that also for the benchmarks
  
- `Todo`
    Improve the code for perfomance, i have seen some major errors in the buffer.go,
    i want 1mb preallocated in and array, if the packages are bigger or 1mb is not enough use the allocation.
  
- `Todo`
    investigate and verify the specifications/README.md use https://infosys.beckhoff.com/english.php?content=../content/1033/tcadscommon/12439470475.html&id=
    and https://github.com/beckhoff/ads and https://www.nuget.org/packages/Beckhoff.TwinCAT.Ads

- `Todo`
    improve the unit testing

- `Todo`
    improve performance

- `Todo`
    check the beckoff docs what is acutaly missing
  

    
## Later

<!-- Put useful lower-priority or exploratory work here. Mark unverified ideas as needing investigation. -->

- `Todo`
    what is needed for a release


## Completed

<!-- Move completed items here with a completion date. Keep entries brief. -->

_No items completed yet._

---

## Item template

Use this template when adding an item:

```markdown
### [P2] Short, actionable title

- **Status:** Todo
- **Context / impact:** What is wrong or what meaningful improvement is needed?
- **Next step:** The concrete action or investigation required.
- **Acceptance criteria:** What must be true for this item to be considered complete?
- **References:** Relevant files, symbols, tests, benchmarks, profiles, or issue links.
```

For performance work, include measurements or profiling evidence when available. If the bottleneck is only suspected, label the item as an investigation rather than stating it as a confirmed problem.
