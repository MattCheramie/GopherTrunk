---
layout: page
title: Cutting a release
description: How to tag, build, and publish a new GopherTrunk release end-to-end
nav_group: Reference
---

# Cutting a release

This is the maintainer-facing walkthrough for publishing a new
GopherTrunk version. The release workflows
(`.github/workflows/release.yml`, `.github/workflows/installer.yml`)
do almost all of the heavy lifting — this doc covers what humans
need to do before, during, and after.

## Pre-release checklist

Run these on a clean checkout of `main` at the commit you intend to
tag. Anything failing means the tag isn't ready.

- [ ] `git status` is clean and `git pull --ff-only origin main` is
      a no-op (you're at the tip of `main`).
- [ ] `gofmt -l .` prints nothing. CI gates this since v0.1.5; if it
      fails, run `gofmt -w .` and commit before tagging.
- [ ] `make lint` (= `go vet ./...`) clean.
- [ ] `go test -race -count=1 ./...` green. Slow but matches CI.
- [ ] `make integration` green (the dispatch table of per-protocol
      control-channel integration tests; see `Makefile`).
- [ ] `make release-dry-run VERSION=vX.Y.Z` produces a Linux binary
      under `dist/dry-run/gophertrunk` and `gophertrunk version`
      prints the expected version / commit / build time.
- [ ] `make version-refs-check` passes (the same check CI runs as the
      `version-refs` job): CHANGELOG.md / README / docs fallback all
      still name the newest stable tag, so you are starting from a
      consistent state.
- [ ] `CHANGELOG.md` `[Unreleased]` section covers every merged PR
      since the previous tag. Cross-check with:
      ```sh
      git log <prev-tag>..main --oneline
      ```
      Any PR mentioned in that log but not in the CHANGELOG needs a
      bullet before tagging.
- [ ] No open issues blocking release on reference hardware
      (NESDR Smart v5, RTL-SDR Blog v3 / v4) — see
      [hardware.md](hardware.md). If something's broken on the
      reference hardware, document it in the release notes or hold
      the release.

## Tagging

1. **Promote `[Unreleased]` and bump every hand-maintained version
   reference in one go:**
   ```sh
   make release-prep VERSION=vX.Y.Z
   ```
   This runs `scripts/release-refs.py bump`, which renames
   `## [Unreleased]` to `## [vX.Y.Z] — YYYY-MM-DD` (inserting a fresh
   empty `## [Unreleased]` above it, or a placeholder heading if
   nothing was recorded), and points `README.md`'s Quick Start
   `VERSION=` line and the docs site's fallback tag
   (`docs/_includes/latest-version.html`) at the new version. It is
   idempotent and verifies itself. Commit and push:
   ```sh
   git add CHANGELOG.md README.md docs/_includes/latest-version.html
   git commit -m "release: vX.Y.Z"
   git push origin main
   ```
   If you skip this step, the release workflow's `version-refs` job
   does the same bump after publishing and opens a
   `release/refs-vX.Y.Z` PR for it — merge that promptly, because
   the `version-refs` CI job is red on `main` until the references
   catch up with the tag. If the repository does not allow GitHub
   Actions to create pull requests, the job still pushes the branch
   and leaves a warning with a compare link in the run summary;
   open the PR from that link (the release run stays green).

2. **Create and push the annotated tag.** Annotated (not
   lightweight) so `git describe` produces a useful version string
   inside the binary's ldflags:
   ```sh
   git tag -a vX.Y.Z -m "vX.Y.Z"
   git push origin vX.Y.Z
   ```

   **Or start the release from the Actions tab** instead of pushing a
   tag: *Actions → Release → Run workflow*, pick the branch (`main`
   for an ordinary release) and type the version. The workflow then
   creates the tag itself, on the commit it built. The version box has
   no default, so the run cannot start until you type one.

3. **Watch the release workflow.** The push (or the dispatch) triggers
   `.github/workflows/release.yml`, which:
   - checks the version first (the `preflight` job) and stops before
     building anything if it is wrong; see
     [The version check](#the-version-check) below,
   - builds `gophertrunk.exe` (amd64 + arm64) and the Windows
     installer (Zadig-bundled, Inno Setup); both binaries are linked
     with a version resource and a manifest, and the build fails if
     either lacks them (see
     [Windows builds and antivirus](#windows-builds-and-antivirus)),
   - builds Linux + macOS tarballs for amd64 and arm64,
   - builds all three web consoles (standard + Signal Lab + Config
     Builder), embeds them in every binary, and stages them under
     `gophertrunk-web/` in the Linux and macOS tarballs and the Windows
     installer, and on their own as `gophertrunk-<version>-web-consoles.zip`.
     The Windows portable ZIPs leave them out (see
     [Windows builds and antivirus](#windows-builds-and-antivirus)),
   - computes `SHA256SUMS` over every file,
   - attaches everything to a new GitHub Release whose body is
     the fixed per-platform install blurb from `release.yml` plus
     GitHub's auto-generated notes (`generate_release_notes: true`,
     i.e. the merged-PR list since the previous tag). The release
     body does **not** read `CHANGELOG.md`, which is why step 1
     above has to happen by hand.

   If any job fails, the release won't publish. Fix and re-tag with
   a fresh patch number — do not delete-and-recreate a tag that
   ever went public, since GitHub's tag deletion is not retroactive
   for clones.

## Windows builds and antivirus

The Windows builds are not code-signed. Microsoft Defender removed the
v1.4.8 portable `.zip` while the browser downloaded it, and accepted the
installer (issue #1460). The detection was `Program:Script/Wacapew.A!ml`
on the `.zip`: a cloud machine-learning verdict on script content. The
only scripts in that `.zip` were the standalone web consoles' JavaScript
under `gophertrunk-web/`, which the binary already serves from its own
embedded copy.

What the workflow does about it:

- `scripts/windows-resource.sh <version>` generates
  `cmd/gophertrunk/rsrc_windows_{amd64,arm64}.syso` from
  `installer/windows/winres.json.in` with a pinned
  `github.com/tc-hib/go-winres` (run with `go run pkg@version`, so nothing
  is added to `go.mod`). The Go toolchain links a `.syso` that sits beside
  a package into its binary, so the two `go build` steps need no change.
  The objects hold a version resource (product, description, version,
  original file name) and an application manifest (`asInvoker`, long
  paths, Windows 10 and later).
- `scripts/check-windows-resource.py <exe> <version>` reads each built
  `gophertrunk.exe` and fails the job unless both are there with this
  release's version. Nothing else notices when the generation step is
  skipped: the build succeeds without the resource.
- The PR workflow (`installer.yml`) runs the same two steps, for both
  architectures.
- The portable ZIPs (amd64 and arm64) are built without `gophertrunk-web/`,
  and `scripts/check-windows-zip.py <zip>` fails the job if any script
  file (`.js`, `.html`, `.ps1`, `.bat`, `.vbs` and the like) is in one, or
  `gophertrunk.exe` is missing. The PR workflow builds the amd64 ZIP the
  same way and runs the check. The consoles ship as their own
  `gophertrunk-<version>-web-consoles.zip`. Its tests run in
  `make release-refs-test`.

The objects are build products (`.gitignore`). `make windows-resource`
makes them for a local Windows cross-build and `make clean` removes them;
a stale one left in `cmd/gophertrunk/` would be linked into every later
Windows build with the old version in it.

None of this is a signature, and whether it changes any scanner's verdict
has not been measured. When a release is reported as detected:

1. Ask for the detection name and the affected file (Windows Security →
   Protection history). A name ending in `!ml` is a cloud heuristic.
2. Submit the file at <https://www.microsoft.com/wdsi/filesubmission> as
   a software developer, "incorrectly detected". A withdrawn detection
   covers that file only; the next release is a new file.
3. Do not rebuild or re-upload an asset of a published release to get a
   different hash: `SHA256SUMS` and everyone's downloads would no longer
   agree.

Signing the binaries and the installer (an Authenticode certificate, or a
signing service for open-source projects) is what removes the cause. It
needs an identity and a certificate the project does not have, so it is
not part of the workflow.

## The version check

The first job of the release workflow runs
`python3 scripts/release-refs.py preflight <version>` on the commit
being released, and every build job waits for it. It refuses the run
unless all three hold:

- the version is a well-formed `vX.Y.Z`, or `vX.Y.Z-suffix` for a
  prerelease;
- a tag of that name does not already exist on a *different* commit
  (a published tag is never moved);
- the version is newer than every release tag already in that commit's
  history.

The third rule looks at the commit's own history, not at every tag in
the repository. A patch release cut from an older release branch (see
[Patch releases](#patch-releases)) therefore still passes, while
`v1.4.1` typed on `main` after `v1.4.2` does not.

It exists because of release run #140 (20 November 2026). The dispatch
form used to pre-fill a placeholder, the run was started with it still
in the box, and nothing looked at the version: every artifact was built
and published as a `v0.0.0` pre-release, tagged on the v1.4.2 commit.

To try a version before a release, on a full clone (`git fetch --tags`
first; the check refuses a shallow clone, because it cannot see the
history):

```sh
python3 scripts/release-refs.py preflight vX.Y.Z
```

`make release-refs-test` runs the check's own tests; CI runs them in
the `version-refs` job.

## Post-release

- Merge the `release/refs-vX.Y.Z` PR if the workflow opened one
  (i.e. you tagged without running `make release-prep`). The README
  Quick Start `VERSION=` snippet and the docs-site fallback in
  `docs/_includes/latest-version.html` are covered by that step;
  `downloads.md` is fully `{{ ver }}`-templated and needs nothing.
- Sanity-check the published `gophertrunk-<ver>-windows-amd64-setup.exe`
  on a real Windows 11 machine — install, run Zadig from the Start
  Menu, run `gophertrunk sdr list`, uninstall and confirm the
  cleanup prompt. The Windows installer has the most moving parts
  (Inno Setup script + Zadig bundle + uninstaller cleanup), so
  smoke-testing it post-release catches regressions the headless
  CI can't.
- Announce in whatever channels the project uses.

## Patch releases

If a fix needs to ship without all of `main`'s unreleased feature
work:

1. Branch off the previous tag: `git checkout -b release/vX.Y vX.Y.0`.
2. Cherry-pick the fix commits onto the release branch.
3. Bump the patch component in `CHANGELOG.md` and tag from the
   release branch (`git tag -a vX.Y.Z release/vX.Y`).
4. Push the branch + tag.

Don't tag patch releases off `main` if `main` contains unreleased
feature work — the patch would silently ship every unreleased
feature too.

## Rolling back

If a published release has to be pulled:

- **Don't delete the tag or the GitHub Release.** Edit the release
  description to mark it superseded and point to the replacement
  version.
- Tag a fresh patch release with the fix.
- Update `README.md` and `docs/downloads.md` to the new patch.
