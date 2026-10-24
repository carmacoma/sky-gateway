# sim: stand-ins for the outside APIs

One small server (own Go module, standard library only) that answers like the APIs we depend on when they cannot be reached, at their **real paths**, so a caller changes only its base address. Design and reasons: [docs/data-sources.md](../docs/data-sources.md).

| Fake | Served at | A caller sets | State |
| --- | --- | --- | --- |
| TAB racing | `/v1/tab-info-service/racing/dates/...` | the gateway's `TAB_API_ROOT=http://localhost:8095/v1/tab-info-service/racing/dates/` | built (the old `server/fakeapi`) |
| Sky tips feed | `/ott-tips` | the gateway's `TIPS_FEED_URL=http://localhost:8095/ott-tips` | answers 501 until built |
| Sky Data-DigiAPI | `/meetings`, `/races`, `/racetips`, `/racedetails`, `/racerunners`, `/raceresults`, `/exoticresults`, `/racepools`, `/rundown`, `/races-schedule-by-channel`, `/tab-odd-runners-market-order` | whatever reads it | answers 501 until built |

    cd sim && go run .          # :8095
    cd sim && go test ./...

TAB replays the recording the graphics server writes in live mode (`SIM_DATA`, default `../server/fixtures/live`), falling back to the checked-in fixtures (`SIM_FIXTURES`). It rewrites links to itself (`SIM_PUBLIC_BASE`), shifts timestamps so the earliest race still to run is five minutes away (`SIM_SHIFT=false` to keep real times), and makes up a field for a race with no recording (`SIM_GENERATE=false` to 404 instead). Other settings: `LISTEN` (default `:8095`).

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

Events so far: `tab` `race-status` (a race's `raceStatus` in the meetings list and its detail). Scratchings and the Sky fakes' events come with them.

`server/fakeapi` is the same TAB replay as before; it goes when everything points at `sim`.
