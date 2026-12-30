# Commit strategy

## Rules
1. **One logical change per commit.** A package with its tests, one feature end to end, one fix, or one docs update. If the message needs "and", it is probably two commits.
2. **Commit whenever something significant works**: a package compiles with tests passing, a feature works end to end, a bug is fixed with a test. Don't let finished work sit uncommitted.
3. **Every commit builds and passes**: `gofmt -l .` empty, `go vet ./...`, `go test ./...` (server), and Gradle `assembleDebug` / unit tests (android) when that part changed. Run `scripts/e2e-hub.sh` before commits that touch `ingest`, `hub`, `web`, `rtsp` or `record`.
4. **No co-author trailers** (no `Co-Authored-By:` and no tool attribution lines). This is the owner's preference.
5. Tick the matching task in `docs/ROADMAP.md` **in the same commit** as the work.
6. Never commit secrets (keystores, `*.jks`, `.env`, pairing files, `data_dir` contents).

## Message format: Conventional Commits
```
<type>(<scope>): <imperative summary, ≤ 72 chars>

<why this change, what it does, anything surprising. Wrap at 72.>
```
**Types**: `feat`, `fix`, `perf`, `refactor`, `test`, `docs`, `build`, `ci`, `chore`.

**Scopes**: `wire`, `hub`, `ingest`, `camclient`, `web`, `ui`, `rtsp`, `mp4`, `record`, `relay`, `adb`, `config`, `cmd`, `tools`, `android`, `ios`, `docs`, `ci`, `packaging`.

Examples:
```
feat(ingest): promote standby path when primary goes silent
fix(mp4): write length-prefixed NAL units in samples
test(web): cover PIN rate limiting
docs(roadmap): tick phase 1 mDNS task
```

## Branches, tags, releases
- `main` is always green. Work on short-lived branches named by phase, e.g. `p1/mdns`, `p2/android-capture`. Push them to GitHub as you go. When a branch is done and CI is green, merge it into `main` as it is (fast-forward, or a merge commit if `main` moved on): no rebasing, no squashing.
- Each phase has a GitHub issue. Tick its tasks there as well as in `docs/ROADMAP.md`, and close it when the acceptance checks pass.
- When a phase's acceptance checks pass: tag `v0.N.0` on `main` and write release notes from the commit summaries. The Android workflow attaches the APK to the release.
- Breaking protocol changes bump `proto` in `docs/PROTOCOL.md` and must keep the hub accepting the previous version for one release.

## History so far
The initial history was committed in this style (one commit per package or feature, oldest first), so `git log --oneline` reads like a build log of Phase 0.
