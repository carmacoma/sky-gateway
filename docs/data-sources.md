# Combining data from more than one API

> Moved here from `carmacoma/2026-graphics-system-poc` (`docs/data-sources.md`) on 2026-12-03; its history up to then is there. `gateway/...`, `sim/...` and `fixtures/...` in this page are in this repository; `server/...`, `scripts/...`, `apps/...`, `packages/...` and other `docs/...` are in [carmacoma/2026-graphics-system-poc](https://github.com/carmacoma/2026-graphics-system-poc). Each outside API's own notes are in `carmacoma/apiCollection` (private).

**Status: a note on how it works now and what to do next (2026-10-24). The simulator's skeleton is built (`sim/`: the TAB fake with scratch events, the tips feed fake, the clock, failure switches and a scripted timeline; and the Data-DigiAPI fake, made from the same day); the rest is not.**

The server turns TAB data, and the Tips Portal's tips, into the one racing data every display draws. More outside APIs are coming (Sky's Data-DigiAPI is next), and each has to be lined up with the others. This note says whether the Go server can do that, where it will start to hurt, and what to change and when.

## How it works now

| Part | What it does | Where |
| --- | --- | --- |
| Gateway | The only caller of outside APIs: cache, rate limit, breaker, a keyed contract. One file per upstream (`tab`, `tipsfeed`). | `gateway/` |
| `Source` | The server's view of TAB: `Meetings`, `Race`, `Approximates`, `Prefetch`. Live, cache, fixture and fake all implement it. | `server/source.go` |
| `Feed` | Polls the `Source` on a timer, builds the racing data, publishes what changed, works out the event log. | `server/feed.go` |
| `Portal` | The Tips Portal's tipsters and tips. Not a `Source`: a concrete field on `Feed`, attached to each race while the runners are built. | `server/portal.go`, `server/runners.go` (`r.Tipsters = f.portal.Tips(...)`) |
| Racing data | `RacingData`, `Race`, `Runner`: TAB's shape, with the tipsters hung off it. | `server/protocol.go` |

So TAB is the base and everything else is attached to it by code written for that source. The joins are on `date`, a venue code, a race number and a runner number.

## Is it enough?

For one or two more sources that only add to a race or a runner, yes. Go is not the limit (it is good at this: types, concurrency, small binaries). The limit is that every new source is wired in by hand, and four things get worse with each one.

1. **No shared identity.** Each source names venues in its own way, and they disagree. The first day of the feed and the Data-DigiAPI showed it:

   | Venue | TAB mnemonic | Tips feed `BravoCode` | Tips feed `SkyTrackCode` = DigiAPI `LocationCode` | DigiAPI `BravoCode` |
   | --- | --- | --- | --- | --- |
   | Kembla Grange | not in our TAB crawl | `KGR` | `KEG` | `KGR` |
   | Ballarat greys | `BAL` (the Ballarat meeting in our crawl) | `BAL` | `BAR` | `BAL` |
   | Randwick (Royal) | | `RAN` | `RAN` | `RAN` |
   | Randwick-Kensington | | `RKE` | | |

   The DigiAPI wants its `LocationCode` as a parameter, and the tips feed's `BravoCode` is the code the portal's importer matches against TAB. (The Randwick-Kensington row is from Brendan, not from a crawl; we have not seen it in the data yet.)

   Randwick and Randwick-Kensington are different tracks that are never on the card on the same day, so a name must never overrule a code. Today the portal's importer carries its own matching rule for this (the code first, then the name only when TAB lacks the code). With four sources, each would grow its own.
2. **No freshness per source.** The gateway knows how old each upstream's copy is (`x-data-origin`, `x-data-age-ms`, `x-data-stale`). The server folds that into one data light, so a controller cannot tell fresh prices with old tips from the reverse.
3. **One cadence.** Prices change in seconds. Tips, form and results change in minutes or hours. One poll loop either over-asks the slow ones or under-asks the fast one.
4. **The event log diffs one shape.** It compares two versions of the racing data. A new source whose changes matter (a rundown, results) means teaching the diff about it.

## What to do

```mermaid
flowchart LR
  GW["Gateway<br/>fetch, cache, breaker, freshness<br/>one file per upstream"]
  subgraph server["Go server"]
    BASE["Base: TAB<br/>meetings, races, runners, prices"]
    ENR["Enrichers, each with its own cadence,<br/>freshness and failure<br/>tips, DigiAPI, ..."]
    IDS["Venue identity<br/>one table: each source's code to one venue"]
    DATA["Racing data<br/>+ per-source freshness<br/>+ event log"]
  end
  GW --> BASE
  GW --> ENR
  IDS --> BASE
  IDS --> ENR
  BASE --> DATA
  ENR --> DATA
```

- **Now:** change nothing. Two sources work.
- **At the third source:**
  - **An enricher interface.** Each extra source implements something like `Enrich(ctx, day, *RacingData)`. It has its own cadence and its own freshness stamp. If it fails, only its own fields go stale or are missing. The portal and the DigiAPI become enrichers, and TAB stays the base.
  - **One venue identity table.** A single file maps each source's venue code to one venue (and its race numbers and runner numbers to one race and one runner). It replaces the importer's fallback. The DigiAPI's `/meetings` already returns `LocationCode`, `BravoCode` and `VenueMnemonic` together, so it can seed the table.
  - **Freshness per source in the data status.** The controller's data light shows the oldest source, and says which.
- **Keep the gateway as the fetch layer.** A new source is one upstream file there (fetch, cache, key). Do not put the combining there: it stays a dumb, uniform edge.

## The larger option, later

A separate "racing data" service that does all the combining and publishes one clean dataset to NATS, with the graphics server only consuming it and owning the on-air state. It suits many sources or a second consumer of the same data. It is too much now. The enricher interface is the step toward it, so nothing built before then is thrown away.

## Simulating the sources

For testing when TAB or Sky cannot be reached: **separate fakes that look like each real API, driven by one shared scripted day.** Not one fake of the combined data.

- The combined data is what our own code makes. A fake of it skips the parts that break: each API's field names and quirks, the code disagreements above, empty answers, a pick missing from a tip, a source that is slow, stale or down. Those are exactly what the gateway, the parsers, the importer and the identity table must survive.
- One scripted "world" keeps the fakes agreeing: venues, races, runners, tipsters, and a timeline ("at +2 minutes scratch runner 6 in R3", "R1 closes", "R1 pays"). Each fake renders the world in its API's shape. A late scratching then arrives from TAB, and the tip with that pick changes in the tips feed and the DigiAPI, the way it does for real.
- The sim (formerly `fakeapi`) already does this for TAB from a recording. It grows the timeline, and the Sky fakes (the tips feed and the DigiAPI) are built beside it from the saved answers.
- Each fake takes failure switches (error, delay, empty, stale) so the breaker, the data light and the enrichers' failure rules can be tested.
- **One small separate server, `sim/`** (its own Go module, standard library only, like `gateway/`; it can move to its own repository later). It serves each API at that API's real paths, so a caller changes only the base address:

  | Serves | At | A caller sets |
  | --- | --- | --- |
  | TAB racing | `/v1/tab-info-service/racing/dates/...` | the gateway's `TAB_API_ROOT` |
  | Sky tips feed | `/ott-tips` | the gateway's `TIPS_FEED_URL` |
  | Data-DigiAPI | `/meetings`, `/races`, `/racedetails`, ... | the gateway's `DIGIAPI_URL` (full key only; crawl it with `scripts/tab-crawl-and-push.sh --digiapi`) |
  | Sky track list | `/skytracks/list` | the gateway's `SKY_TRACKS_URL` (full key only; Sky's network only; kept a week) |
  | Sky Data-DigiAPI | `/meetings`, `/races`, `/racetips`, `/racerunners`, ... | the base URL of whatever reads the DigiAPI |

  The paths do not collide, so one port serves all of them. A control surface under `/__sim/` sets the scenario, moves the clock and flips the failure switches. It replaced `fakeapi`, and the graphics server, the gateway and the portal run against it unchanged.
- The combined-data fixture mode stays for display work, where the data's source does not matter.

## What the sources look like

Seen in the 2026-10-24 crawls, so the next steps can be sized.

| Source | What it gives | Not known |
| --- | --- | --- |
| TAB | Meetings, races, runners, prices, scratchings, results (via the gateway) | |
| Tips feed (`/ott-tips`) | One message of rows (tipster, venue, race, place, runner number, `Special`, `Late`); a pick that was scratched is dropped | Whether it ever sends `Update` or `Delete` |
| Data-DigiAPI | `/meetings` (66 for the day, many overseas), `/races`, `/racetips` (with the horse's name, tipster id, `Special`, `Late`, a fixed-odds price), `/racerunners` (ratings, early speed, wet predictor, last starts, trainer, rider, silk colour), `/raceresults`, `/exoticresults`, `/racepools`, `/racedetails` | `/tab-odd-runners-market-order` has never returned anything. Since this note: the channel schedule answers once it is given a `trackcode` (2026-10-26), `/rundown` answers only for `tabState=VIC`, and `/getliverundown` answers with its new parameters (2026-12-09). apiCollection `apis/digiapi/NOTES.md` has the detail |

The DigiAPI's `/racetips` covers what `/ott-tips` does and adds names and ids, so one tips source could replace the other. That is a choice to make with real data from both for the same races, not before. (Made with real data on 2026-10-26: `/racetips` holds only the form experts, with identical picks, and the feed has every tipster, race callers included. So the feed stays the source of picks, and `/racetips` adds only a stable `TipsterID`. apiCollection `apis/digiapi/NOTES.md`, "Tips: the feed against `/racetips`".)

## Open questions

- Which of the DigiAPI's data goes on air, beyond tips? (Ratings and form, results and dividends, the rundown.) That decides which enrichers are worth building first.
- Should the portal keep importing the tips, or should the graphics read the DigiAPI directly for tips the portal has no edit for? Today the portal is the only door to tips by decision (see the project log).
- How long do we wait for a slow or failing source before the data light turns amber? Today it is one rule for TAB.
