# sternlight

[![CI](https://github.com/happyx94/sternlight/actions/workflows/ci.yml/badge.svg)](https://github.com/happyx94/sternlight/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/happyx94/sternlight.svg)](https://pkg.go.dev/github.com/happyx94/sternlight)

A command line tool for the HTTP API of a [Frigate](https://github.com/blakeblackshear/frigate) NVR. Pull a
snapshot, grab the clip of last night's alert, cut an export, mark reviews as seen, from a terminal, a cron job
or a script. One static binary, tables for people and `--json` for scripts.

Unofficial. It works with Frigate but isn't made, endorsed or supported by the Frigate project. Built on
[frigate-client-go](https://github.com/happyx94/frigate-client-go) and tested in CI against Frigate 0.18.4.
sternlight by Lu Labs, maintained by [@happyx94](https://github.com/happyx94).

## Install

Download a binary for Linux, macOS or Windows (amd64 and arm64) from
[Releases](https://github.com/happyx94/sternlight/releases), or build it:

```sh
go install github.com/happyx94/sternlight@latest
```

## Setup

```sh
export FRIGATE_URL=http://frigate.lan:5000
```

Port 5000 needs no login. For the authenticated port (8971), give it a user and a password file, or a JWT:

```sh
export FRIGATE_URL=https://frigate.lan:8971
export FRIGATE_USER=viewer
export FRIGATE_PASSWORD_FILE=~/.config/sternlight/password
# or: export FRIGATE_TOKEN_FILE=~/.config/sternlight/token
```

Check it with `sternlight system check`, which connects, logs in and prints the server version, your role and
the cameras you can see. It exits 1 and names the step that failed.

8971 ships with a self-signed certificate. Point `--ca-file` (or `FRIGATE_CA_FILE`) at it, or pass `--insecure` if
you know what you're connecting to.

Secrets only come from files or the environment, never from flags, so they stay out of shell history and `ps`.
For a proxy in front of Frigate (Cloudflare Access, an auth proxy, basic auth), put its headers in a file, one
`Name: value` per line, and point `--header-file` or `FRIGATE_HEADER_FILE` at it. If that includes an
`Authorization` header, the Frigate login travels as a cookie instead. Credentials in the URL itself are refused.

```
CF-Access-Client-Id: 1234.access
CF-Access-Client-Secret: ...
```

## Examples

```sh
sternlight cameras list
sternlight cameras snapshot driveway -o now.jpg

sternlight events list --label person --after 12h
sternlight events list --camera front,back --zone porch --has-clip --limit 10
sternlight events show 1766232000.5-abc123
sternlight events snapshot 1766232000.5-abc123 --bbox --crop
sternlight events clip 1766232000.5-abc123 -o porch.mp4
sternlight events retain 1766232000.5-abc123
sternlight events create front_door doorbell --duration 20s
sternlight events delete 1766232000.5-abc123 --yes
sternlight events timeline 1766232000.5-abc123
sternlight events labels --camera driveway
sternlight events plates
sternlight events plate 1766232000.5-abc123 ABC1234

sternlight reviews list --severity alert --reviewed=false
sternlight reviews mark 1766232000.1-xyz 1766232900.4-uvw
sternlight reviews clip 1766232000.1-xyz --padding 5s
sternlight reviews summary --days 7

sternlight recordings summary driveway --tz America/Chicago
sternlight recordings gaps --after 24h
sternlight recordings clip driveway --start "2026-12-20 18:30" --end "2026-12-20 18:35"

sternlight exports start driveway --start 30m --name "delivery" --download -o delivery.mp4
sternlight exports list --camera driveway
sternlight exports delete driveway_abc123 --yes

sternlight cases create "Package theft" --description "Dec 20, porch"
sternlight cases assign <case-id> driveway_abc123 porch_def456
sternlight cases archive <case-id> -o case.zip

sternlight system check
sternlight system stats
sternlight system config | jq '.cameras | keys'
```

Follow along as things happen:

```sh
sternlight events watch --camera front_door --label person
sternlight reviews watch --severity alert --type new --json | jq -r '.review.camera'
sternlight events watch --since 1h --type end --count 1
```

`watch` polls the API (every 5s, `--interval` to change) and prints one line when something starts and one when
it ends, as JSON lines with `--json`. What's already there when it starts is skipped unless you pass `--since`.
It keeps trying through network blips and stops on a login or permission error. It compares times with the
server, so keep the two clocks within a few minutes of each other.

Shell completion:

```sh
source <(sternlight completion bash)          # add to ~/.bashrc
source <(sternlight completion zsh)           # add to ~/.zshrc
sternlight completion fish > ~/.config/fish/completions/sternlight.fish
```

Times take RFC 3339, `YYYY-MM-DD` or `YYYY-MM-DD HH:MM[:SS]` in local time, Unix seconds (the form in event IDs),
or a duration back from now like `90m`, `12h` or `7d`. Tables show local time; `--utc` switches both.

Scripting:

```sh
# Mark every unreviewed alert from the last day as seen.
sternlight reviews list --severity alert --reviewed=false --after 24h --json \
  | jq -r '.[].id' | xargs -r sternlight reviews mark

# Save the snapshot of every person seen at the door tonight.
sternlight events list --camera front_door --label person --after 8h --has-snapshot --json \
  | jq -r '.[].id' | while read -r id; do sternlight events snapshot "$id"; done
```

Files land under a name built from the ID unless you pass `-o`. `-o -` writes to stdout. An existing file is left
alone unless you add `--force`, and an interrupted download leaves no partial file.

Exit codes: 0 ok, 1 error, 2 usage, 3 not found. Commands that delete things want `--yes`.

## What it covers

| Group | Commands |
| --- | --- |
| `events` | list, show, watch, timeline, snapshot, thumbnail, clip, retain, unretain, describe, sublabel, plate, labels, sublabels, plates, create, end, delete |
| `reviews` | list, show, watch, summary, mark, unmark, clip, delete |
| `cameras` | list, snapshot |
| `recordings` | list, summary, gaps, clip |
| `exports` | list, show, start, wait, download, rename, delete |
| `cases` | list, show, create, edit, assign, archive, delete (Frigate 0.18) |
| `system` | check, version, stats, config |
| `completion` | bash, zsh, fish |

`reviews delete` is not a cleanup of the review list. It deletes the item for every user, and Frigate also deletes
every recording segment of that camera that overlaps it, so clips of the tracked objects in it stop playing
(snapshots stay). sternlight checks every ID first and deletes nothing if one is unknown or still in progress, since
Frigate would write an ongoing item back.

`events timeline --camera` lists the oldest entries Frigate still has; pass event IDs for recent objects.

Writes like rename, delete, plate and case changes need an admin login (or port 5000). CI runs against Frigate 0.18.4;
older versions lack some endpoints, such as cases and recording gaps (0.18) and license plates (0.16).
`reviews clip` cuts the item's time range from the camera's recordings, as Frigate 0.18's own review clip does, so it
doesn't need that 0.18 endpoint.

## License

Apache-2.0
