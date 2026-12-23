# Using little-wd

`little-wd` without a command opens the full-screen program. It shows what the
watchdog sees and changes its config. The watchdog itself runs as a service;
quitting `little-wd` does not stop it.

The pictures show a demo homelab.

## The list

![The list at 120 columns: this machine, then the hosts with their checks, Photos failing; details of the line under the cursor on the right](images/status.png)

`little-wd` opens on the list of checks. What is wrong shows at once, and every
action is a key on the list, shown in the bottom line.

One line per check, in three groups: **This machine** (CPU, memory, disk,
temperature), then **Hosts** (each host with two or more checks, under its name:
the IP or host name from the address, without port or path), then **Services**
(checks alone on their host). A host line shows the worst state of its checks. A check named like its host line
says its kind after the name, `nas.lan (ping)` or `nas.lan (up check)`; so do two
checks with the same name, also in `little-wd status` and in an alarm. Two of the
same kind show their address instead, `Wiki (http://a.lan/)`, without a password
or query, and as the last resort their config key. No two checks are shown alike.
That is only how the name is shown: the config, the keys and the history stay as
they are.
A check the config has but the service has no result for yet is listed as `checking`;
a machine check that is switched off is listed as `off`. The four machine checks are on
from the start; `e` on one changes its limit or switches it off.

| Column | Means |
|---|---|
| State | `OK`, `FAIL`, or `checking`: no result yet, or the last try failed and `FAIL` is not shown yet |
| Last result | what was checked: `web 200, 41 ms`, `port open, 1 ms`, `ping answers, 3 ms` |
| Since | when this state began (an OK at most since the service start); left out below 56 columns of list |

A yellow `OK` answers, but not as the address promised: `port open, no
website`. It sends no alarm. The counters ("1 of 3 tries failed", "1 of 2 good
tries after a FAIL") are in the details, in a sentence. The CPU check needs its
average (15 minutes by default) after every start of the service; until then it
is `checking`, and the details say when the verdict comes.

The header counts what the list shows: `all OK` only when every line is `OK`,
otherwise for example `5 OK, 1 checking`; `FAIL` comes first (`2 FAIL`).

| Key | Does |
|---|---|
| `a` | add a check: the list of kinds; on a host or a check with an address the first choice is "TCP port on" that host, so `a` and Enter open its port form with the address filled in |
| `e` | edit the check under the cursor; on a machine check, its limit and on or off |
| `d` | remove the check, or on a host line all its checks (they are listed first), after asking |
| Enter | show the check in full (narrow terminals, see below) |
| `m` | the menu |
| `?` | the keys |
| `q` | quit, after asking |

## Details

![Details of the failing check Photos: state, result, the last 30 minutes and what to do](images/details.png)

The details follow the cursor; they need no Enter on a wide terminal. On a
narrow one, Enter shows them over the whole screen and Esc comes back.

- **Type**, **Address** and **Text** (for a web check), for a machine check the
  **Alarm** limit.
- **State** in one sentence: since when, how many tries failed, when `FAIL` is
  shown. **Result**, and when it was **Checked**. When Telegram is set up, the
  **Telegram** line says when it last sent something for this check, or that it is not
  reachable. Without Telegram there is no such line.
- **The last 30 minutes**: every measurement as a curve, failures in red, and
  one line on what came before the last failed try.
- **The last 24 hours**: how often it answered and how fast. With many checks
  the history is shorter, see [Limits](config.md#limits).
- **What to do**: a short hint for this kind of error, only while the check
  fails. Telegram does not repeat it.

On a host line the details list the host's checks and how each stands.
Below the details, if there is room: this machine, with load, uptime and the last
24 hours as curves of CPU, RAM, disk and temperature (one bar is the highest value
of that stretch). On a low terminal the curves are left out first, then the machine
block.

## Add check, edit, remove

![Add check, Host: the result of each check, shown before anything is saved](images/add-check.png)

`a` asks what to watch: Host, TCP port, HTTP(S), Ping or This machine. On a host or a check
with an address the list starts with one more entry, "TCP port on nas.lan": one more port of
that host. Each has a short form
with only the fields it needs; the name is always optional. A Host is one address
with **Up check**: Ping, TCP port (for a machine that blocks ping; one port that
opens or refuses, with its **Up port** field) or none, and a list of TCP ports. In the TCP port form
`host:22,80,443` makes one TCP check per port; the Host form takes ports only in
its own field. HTTP(S) can require a 2xx status
and a text on the page. "This machine: built-in checks" adds nothing; it is one form for CPU, memory, disk
and temperature, which run from the start (on or off) and the disks to watch, for example `/,/data`; it is not probed, the
limits stay with `e` on each check.

Nothing is saved when you press Enter on the last field. The checks run once and
show one result line each; then Save writes the config. A failed result can be saved
too, with Save anyway, for a service that is down right now. Back returns to the
fields, Discard (or Esc in the fields) writes nothing. A long list of results shows the
failed ones first.

Before Save the form also says:

- when the same address (same type and target) is already watched; the focus
  is then on Back;
- when an edit changed the port or address but left a name that still spells the
  old one (`Local 3030`, now port 22): Save keeps the name, "Rename and save" uses
  the fitting name (`Local 22`). A new name is a new check and its history starts
  empty.

`e` opens the same form for the check under the cursor, filled in. The same name
keeps the check and its history; a new name makes a new check and removes the old
one, and the form says so before Save. A line with an option the form cannot show is
not edited here: the form names the line to change in the config file. On a machine
check, `e` opens its limit with the choice **Check: on / off**; that is the one way
to switch such a check on or off.

`d` asks "Remove ...?" and removes the check from the config only after you
choose Remove. The question starts on Cancel: Tab then Enter, or `y`, removes.
On a host line it asks "Remove all 3 checks of nas.lan?", lists them and removes
them all. A removed check leaves the list at once.

After the very first check of a fresh start (no config file yet) `little-wd`
shows the save message and, after Enter, asks once about notifications:
**Set up Telegram** or **No, show here only**. Both are fine. Nothing is stored for the second answer, the config file exists
from then on and the question is not asked again; Telegram stays in the menu.

## Menu

`m` opens what does not belong to one check:

| Entry | Does | Shows next to it |
|---|---|---|
| Telegram | pair a bot | linked, last message; "off: alarms show here and in the journal" without a bot |
| Dead-man's switch | Healthchecks ping URL and interval | last ping |
| Settings | check interval, alarm and all-clear tries; under Advanced: timeout, state in RAM | the current values |
| Quit | leave `little-wd` (asks first) | |

Settings shows, in a dim line under the fields, what little-wd itself costs: RAM,
CPU and disk writes.

## Wide and narrow terminals

![The list at 160 columns: the details of the check under the cursor and this machine's last 24 hours](images/wide.png)

| Width | Layout |
|---|---|
| from 100 columns | two columns: the list on the left (46 to 90 columns), on the right the details of the line under the cursor |
| 80×24 and anything below 100 | one column; Enter, `a`, `m` and `?` take the whole screen, Esc comes back |

Add check, edit, remove, the menu, Settings, Telegram, the Dead-man's switch and
the help open in the right column, beside the list, and take its place in the one-column
layout. Input fields stop at 40 columns; a longer text scrolls inside the field.

## Keys

`?` shows them on every screen.

| Key | Does |
|---|---|
| ↑ ↓ or `j` `k`, Home, End | move in the list |
| `a` `e` `d` | add, edit, remove (see above) |
| Enter | narrow terminal: show the check in full |
| `m` | menu |
| Tab | next field or button |
| Ctrl-R | show or hide a secret you type (bot token, ping URL) |
| Esc | back, close; it never quits |
| `q` | quit, after asking (from the list) |

## Terminal and colours

- 256 colours where the terminal has them, else 16.
- `NO_COLOR` set: no colours, only bold and reverse.
- Without a UTF-8 locale, plain ASCII lines and marks, and no dog.

## Without write access

| Header shows | Why | Fix |
|---|---|---|
| explore mode, no changes | your login cannot read the config | join the group `little-wd`, log in again |
| read-only | the config directory is not writable | the same |
| service not running | no recent heartbeat from the service | `sudo systemctl start little-watchdog` |

`little-wd` shows the exact command where it is needed.
