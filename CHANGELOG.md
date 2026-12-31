# Changelog

Notable changes to sternlight. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/). Release binaries and checksums are on the
[releases page](https://github.com/happyx94/sternlight/releases).

## [Unreleased]

## [0.3.2] - 2026-12-31

### Fixed

- `NaNd` is no longer accepted as a number of days. It parsed as a valid float, so a flag like
  `--after NaNd` became a meaningless date (in the 1700s on amd64) instead of failing. It now fails
  with the usual `bad duration` error. This covers every flag that takes a time, including `--after`
  and `--before`, `--start` and `--end` on `recordings clip`, and `--since` on `events watch` and
  `reviews watch`.

## [0.3.1] - 2026-12-31

### Fixed

- `reviews clip` works on Frigate before 0.18. It used `/api/review/{id}/clip.mp4`, which only exists
  from 0.18. It now reads the review item and cuts the same range from the camera's recordings.
  Both ends are widened to whole seconds, which Frigate 0.14 needs.
- The output file is checked before any request, so an existing file without `--force` fails right
  away.

### Added

- `reviews clip --padding` adds time before the start and after the end.

## [0.3.0] - 2026-12-30

### Added

- `reviews summary` counts alerts and detections, total and unreviewed, for the last 24h and each day
  (`--days`, 14 by default).
- `reviews delete ID... --yes`. Frigate also deletes overlapping recordings. Nothing is deleted if one
  ID is unknown (exit 3) or still in progress. Needs an admin.
- `events timeline [ID...]`.
- `events labels`, `events sublabels` and `events plates` (plates need Frigate 0.16+), with `--split`.
- `events plate ID PLATE` sets or clears a recognized license plate. Needs an admin.

### Changed

- Built on frigate-client-go v0.6.2.

## [0.2.0] - 2026-12-29

### Added

- `events watch` and `reviews watch` print a line when something starts and when it ends, with
  `--json`, camera, label, zone and severity filters, `--since` and `--count`. They poll the REST API
  and keep trying when the network drops out.
- `system check` connects, logs in and prints the server version, your user and role, and the cameras
  you can see. On failure it exits 1 and names the step.
- `completion bash|zsh|fish`.

## [0.1.0] - 2026-12-29

First release: a command line tool for the Frigate NVR HTTP API, built on frigate-client-go, with
`events`, `reviews`, `cameras`, `recordings`, `exports`, `cases` and `system` commands. Works on port
5000 or on 8971 with a password file or a JWT, and secrets are never taken from flags.

[Unreleased]: https://github.com/happyx94/sternlight/compare/v0.3.2...HEAD
[0.3.2]: https://github.com/happyx94/sternlight/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/happyx94/sternlight/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/happyx94/sternlight/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/happyx94/sternlight/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/happyx94/sternlight/releases/tag/v0.1.0
