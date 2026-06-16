# Branch Protection

The `main` branch is protected in GitHub so changes go through pull requests
and the repository test suite before merge.

Current repository-level protection for `main`:

- Required status checks are enabled with strict branch freshness.
- The required check is `Go tests`, from `.github/workflows/test.yml`.
- Changes must go through a pull request.
- Required approving review count is `0`.
- Admins are included in enforcement.
- Direct pushes to `main` are blocked by the pull request requirement.
- Force pushes and branch deletion are disabled.
- Linear history, conversation resolution, branch locking, and fork-sync
  restrictions are not required.

The protection was applied with the GitHub branch protection API for
`repos/grafana/exp-a3/branches/main/protection`.

Verify the live settings with:

```sh
gh api repos/grafana/exp-a3/branches/main/protection
```
