# sim: stand-ins for the outside APIs

One small server (own Go module, standard library only) that answers like the APIs we depend on when they cannot be reached, at their **real paths**, so a caller changes only its base address. Design and reasons: [docs/data-sources.md](../docs/data-sources.md).

| Fake | Served at | A caller sets | State |
| --- | --- | --- | --- |
| TAB racing | `/v1/tab-info-service/racing/dates/...` | the gateway's `TAB_API_ROOT=http://localhost:8095/v1/tab-info-service/racing/dates/` | built (the old `server/fakeapi`) |
| Sky tips feed | `/ott-tips` | the gateway's `TIPS_FEED_URL=http://localhost:8095/ott-tips` | built: made from TAB's day |
| Sky Data-DigiAPI | `/meetings`, `/races`, `/racetips`, `/racedetails`, `/racerunners`, `/raceresults`, `/exoticresults`, `/racepools`, `/rundown`, `/races-schedule-by-channel`, `/tab-odd-runners-market-order` | whatever reads it | built: made from TAB's day |

    cd sim && go run .          # :8095
    cd sim && go test ./...

TAB replays the recording the graphics server writes in live mode (`SIM_DATA`, default `../server/fixtures/live`) or a crawl file (`SIM_DATA=tab-crawl.jsonl.gz`, from `server crawl`: see the main README), falling back to the checked-in fixtures (`SIM_FIXTURES`). **It replays the day as if it were live** (`SIM_REPLAY=false` to keep the recorded statuses): a race before its start is Normal with no result, for three minutes after it is Closed, then it has its result and is Paying (an abandoned race stays so). The timestamps move so the first race of the day starts five minutes from now, even when the recording is a finished day, so the whole day plays out over its own hours; a `race-status` event still wins. It presents the day that has the most race details under a venue code: a crawl also holds the days to come, which are mostly fixed-odds only and have no codes (the 2026-10-13 to 17 crawl's best day is the 14th: 49 of 58 meetings have a code, and the sim then tips Eagle Farm, Rosehill, Caulfield and others). **The recorded day is presented as today:** every plain date (`meetingDate`, the dates list, `/dates/<date>` in paths and links) moves by the whole days between the recording's latest day and today in Sydney, as the timestamps already move, so a caller that only asks for dates near today (the gateway's readers do) behaves as on a real race day. It rewrites links to itself (`SIM_PUBLIC_BASE`), shifts timestamps so the earliest race still to run is five minutes away (`SIM_SHIFT=false` to keep real times), and makes up a field for a race with no recording (`SIM_GENERATE=false` to 404 instead). Other settings: `LISTEN` (default `:8095`), `SIM_TIPS_MEETINGS` (how many Australian meetings have tips, default 6; 0 for all).
`SIM_DAY` (a date) names the day to present as today when the crawls cover two days that both have races (`scripts/start-sim.sh` sets it to its first branch's day): the next day is then served from its own crawls, real runners and prices, not made up. The dates list is the presented day's, not the latest crawl's.

**The tips feed** is made from the day's racing in the TAB fake, so the two agree. Five made-up tipsters (two race callers, two form experts, and a one-name brand) tip every race of the first few Australian meetings, four places each, drawn from the tipster, day, venue and race, so the same racing gives the same tips every time. A runner scratched in TAB is dropped from the tips that picked it and leaves a gap in the places, as in the real feed; a Special pick comes as two rows (Special 0, then 1); `BravoCode` is TAB's venue code, `SkyTrackCode` is another for a few (KGR and KEG); harness is `T` (TAB says `H`). The fixtures' own races have many scratchings, so a good share of the tips are short. The output goes through the portal's real parser without a problem.

**The Data-DigiAPI** is made from the same TAB day (with the replay, the clock and the scratchings in it), so an open, closed or paying race, a scratched runner and the tips agree across TAB, the tips feed and the DigiAPI. Its field names, wrapper keys (`Meetings`, `Races`, `Tips`, `Runners`, `Resultdivs`, `Exoticdivs`, `Racepools`, `Racedetails`) and codes come from a probe of the real API on 2026-10-24: `LocationCode` is Sky's track code (the `locationCode` parameter takes it; `KEG` for Kembla Grange) and `BravoCode` is TAB's (`KGR`). A test (`testdata/digiapi-fields.json`, names only) fails if a fake endpoint's fields drift from the real ones. Dividends, pools and ratings are made up from TAB's prices (a runner's fixed win price is its win dividend), a missing parameter is a 400, another day is an empty list, and `/tab-odd-runners-market-order` answers empty (it was never seen to answer with anything). `SportCodeId` is 10, 21 and 20 (thoroughbred, greyhound, harness), `DisplayBettingCode` a letter of the meeting's own and R, G or H, `DVT` is "1" and that (the same down every row of a meeting, null for an overseas greyhound meeting), and `MeetingStatus` is Open until every race has finished, then Closed (null for an overseas greyhound meeting), all as the 2026-10-26 crawl showed. Still guessed: a Special pick as one row with `Special` 1 (the tips feed sends two).

It follows what the real one was seen to do (`docs/DIGIAPI.md`, from the crawls of 2026-10-26): every endpoint wants the parameters the real Swagger page lists (a missing one is a 400 naming it: `tabState`, `server`, `racingType` and `trackState` where the real one wants them); `server` `a` and `b` answer with the same content but **their own record numbers** (`MeetingID`, `RaceID`, `RaceTabID`, the runner `Id`, `PoolId`, `divId`), `ControllingToteId` 18 against 16 and a `DVT` on the pools only on `b`, so a reader that keys on a record number fails the way it would for real; race status is `NotRun`, `Running` or `Finished`; `/racedetails` and `/racepools` only for races the recording has (not the ones it makes up); `/racerunners` has `SRCStatus` `R`, `S` (scratched in the recording) or `L` (scratched by a scripted event), a scratched runner keeps its fixed price but has no tote price, and `FinishingPosition` is null before the race and 0 for a runner that did not place; `/raceresults` is place dividend lines, not positions (one row of nulls before the race); `/exoticresults` has win, place, quinella, exacta, trifecta and first four dividends, `Interim` while the race is Interim and `Final` once it pays, and 0 for an exotic with no winning ticket; `/racetips` is the form experts only, for Australian greyhound and thoroughbred races; `/races-schedule-by-channel` answers one row per race only with a `trackcode` (its local times are labelled `Z`; `TabRaceStartTime` is UTC); a race's `Start` is UTC with a `Z` for some meetings and Sydney time with `+11:00` for others; `/rundown` asked with `before` and `after` answers empty, as the real one always did; `/getliverundown` is a bare empty list. The tips feed pages its answer too (see below), and has one tipster spelled `Race Caller`. `server` `c` and `d` (the other site's pair) also fill in `VenueName` on `/meetings` (upper case; `a` and `b` send null) and write an overseas `TrackState` as two letters (`GBR` is `UK`, `IRL` `IR`, `FRA` `FR`, and so on; USA and the Australian states are unchanged), `ControllingToteId` is 16 on `b`, 17 on `c` and 18 (as `a`) on `d`, and `c`'s channel schedule is empty for overseas meetings and otherwise a race out: each meeting's last race missing, or an extra one before the first, with a neighbouring local time on the rest (the UTC time is right). The crawl's `-mirror b,c,d` finds all of these (`docs/DIGIAPI.md`).

## The world, and the controls

The fakes share one world: a clock, a failure switch per API and a scripted timeline. All of it is under `/__sim/`, apart from the real paths:

| | |
| --- | --- |
| `GET /__sim/info` | the world's time, each API (built or not, its switch) and the timeline |
| `POST /__sim/clock?offset=+90m` or `?set=<RFC 3339>` | move the clock (`offset=0` puts it back) |
| `POST /__sim/fail?api=tab&mode=down\|error\|empty\|delay[&seconds=30][&delay=2s]` | `down` answers 503, `error` 500, `empty` 200 with what the real API sends when it has nothing, `delay` answers late. With no `seconds`, until reset |
| `POST /__sim/event` `{"api":"tab","kind":"race-status","params":{"meeting":"R/RKE","race":"2","status":"Closed"}}` | make a change happen now |
| `POST /__sim/timeline` `[{"at":"+2m", ...event...}]` / `GET` | script changes: `at` is `+duration` after the world started, or an RFC 3339 time. The clock moves them too |
| `POST /__sim/reset` | the clock, the switches, the timeline and each API's own changes |

Events so far, all for `tab`: `race-status` (params `meeting` `R/RKE`, `race`, `status`: a race's `raceStatus` in the meetings list and its detail) and `scratch` (params `meeting`, `race`, `runner`, and `status` `Scratched`, `LateScratched` (the default) or `auto`, which follows the cutoff rule: thoroughbreds in NSW, QLD and VIC are late from 08:00 AEDT, in WA from 08:00 AWST = 11:00 AEDT, everything else is late: the runner appears in the meetings list's `scratchings` and is flagged in the race detail, and drops out of the tips feed). The Data-DigiAPI's events come with it.

`server/fakeapi` is the same TAB replay as before; it goes when everything points at `sim`.

## Running the whole stack against it

    SIM=1 scripts/dev-stack.sh            # sim, gateway (TAB and tips feed upstreams pointed at it), NATS, the server in live mode, the displays

Then, with the Tips Portal running with `GATEWAY_URL=http://localhost:8081`, `GATEWAY_KEY=dev-portal-key-00000`, `FEED_URL=http://localhost:8081/tipsfeed/ott-tips` (and `PORTAL_URL`/`PORTAL_KEY` given to `dev-stack.sh` so the server reads its tips), a scratching made in the simulator reaches everything:

    curl -XPOST localhost:8095/__sim/event -d '{"api":"tab","kind":"scratch","params":{"meeting":"R/BNY","race":"1","runner":"5"}}'
    node scripts/sim-check.mjs BNY 1 --show   # the server's view: the race's scratchings, the tips, the event log

The gateway answers from its copy and refreshes in the background (the tips feed's copy lives 30 seconds), so a change can take one more portal import, or one more server poll, to show.

`node scripts/sim-e2e.mjs` (`npm run e2e:sim`) does the above and checks it: it starts the stack, makes a scratching and asserts that it arrives in the tips feed, the gateway, the server's event log and racing data and, with `PORTAL_DIR=../tips-portal`, in the portal's tip for the tipster (the lower picks move up) and then on the server. 31 checks with the portal (19 without), about two minutes; it stops what it started (`KEEP=1` leaves it).

### On macOS

`scripts/dev-stack.sh` and `sim-e2e.mjs` work on macOS (bash 3.2 is enough; `setsid` is replaced by perl, which macOS has). You need Go 1.26 (`go version`), Node 22 (`node -v`), `brew install nats-server`, and `npm install` in the repository root. `sim-e2e.mjs` starts no web apps (`NO_APPS=1`). With the portal: `PORTAL_DIR=../tips-portal node scripts/sim-e2e.mjs` (run `npm install` there too; Node 22.13 or newer for `node:sqlite`).

### In Docker

    TAB_API_ROOT=http://sim:8095/v1/tab-info-service/racing/dates/ TIPS_FEED_URL=http://sim:8095/ott-tips FIXTURE_FILE= \
      docker compose --profile sim up --build

The gateway and the server then run against the simulator and need no internet. It replays `server/fixtures/live`; to replay a crawl, put the file in `server/fixtures/` and add `SIM_DATA_NAME=<its name>`; for several crawls of one day, give the names separated by commas, the latest last (`SIM_DATA_NAME=a.jsonl.gz,b.jsonl.gz`), and the simulator reads them from the same folder (`SIM_DATA_ROOT`, set to `/fixtures` by the compose file; a name that is an absolute path is left alone). `SIM_TIPS_MEETINGS` and `SIM_REPLAY` are passed on. The controls are at `http://localhost:8095/__sim/`. Not tried with Docker (none where it was written): the image's build steps were run by hand and the compose file parsed.

## Race form

The graphics server's mounting yard cards ask for a whole field's form at `.../races/N/form`. The 2026-10-25 TAB crawls recorded it for every race (521 races, about 5,100 runners, each with weight, `last20Starts`, `formComment` and `runnerStarts.startSummaries`), so a crawl replays it as it was. For a race the recording lacks (a made-up race) the fake builds an answer of the same shape from the race's runners (`sim/form.go`), seeded by race and runner so it never changes, marked `_fake`. `SIM_GENERATE=false` turns that off.

## Prices in replay

In replay mode a race's fixed win prices follow the clock. Each runner's `returnHistory` has every price with its time, so `fixedOdds.returnWin` is the latest price at or before the world's now, and the history and `flucs` lose what came after. A race opens at its early prices and drifts to the ones it jumped at, as the real one did. A runner with no history keeps the recorded price.

The tote win price (`parimutuel.returnWin`) has no history of its own, only the last four prices in `marketMovers`, so one crawl replays it at four moments. `SIM_DATA` therefore takes several crawl files of the same day, separated by commas (`SIM_DATA=a.jsonl.gz,b.jsonl.gz,c.jsonl.gz`): every crawl's `marketMovers` and the price it saw when it asked are points on the runner's line, and the latest point at or before the world's now is the price (the latest four are the `marketMovers`; before the first point, the first stands). Where a runner appears in more than one crawl, the latest crawl's answer is the one replayed. The place prices (tote `returnPlace` and `returnExact2`, fixed `returnPlace`) and the exotic pools' approximates (`.../pools/<Quinella|Exacta|Duet|...>/approximates`) have no history at all, only one value per crawl, so they are worked out in a straight line between the two crawls the clock is between (the earlier price stands where either is 0, and the first or last crawl's price stands outside the range). With a single crawl they do not move. Pools other than the ones in the crawls, trifecta and the like, are not in the recording at all. Nothing needs starting by hand: replay is on by default, and the graphics server and the Tips Portal see only the API.
