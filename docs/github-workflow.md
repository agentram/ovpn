# GitHub workflow

These rules apply to all XrayKeeper repositories: Core, Desk, and XrayKeeper Tunnel for Android and iOS. Write Issues, pull requests and reviews in English.

## Start with an Issue

Describe the problem, the expected result and how to check it. A small example with made-up data helps. Report security problems [privately](../SECURITY.md), not in an Issue.

Use Discussions for questions and early ideas. When an Issue is shared by several repositories, open it where the result is visible to the user and link it from the others.

## Open a pull request

- Link the Issue: `Closes #55` when the change completes it, `Refs #55` or `Refs owner/repository#55` when it does not.
- Say what changed, why, and who is affected. Add a screenshot or a short example when it helps.
- List the checks you ran, where you ran them and the result. Local tests, CI, an emulator and a real device are different evidence. Say what you did not check.
- For a release, keep `VERSION`, the version in the README and the first numbered entry of `CHANGELOG.md` the same. Each repository describes its own release steps.

## Review

- Put comments on the lines they are about, and finish with a verdict.
- Answer with the fix or the decision before you resolve a thread. Leave a thread open while it needs evidence.

## Keep private data out

Use made-up names, addresses and keys in Issues, pull requests, tests and screenshots. Look through logs, packages and images before you attach them.
