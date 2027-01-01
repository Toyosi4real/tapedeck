# Tapedeck

Record your app's calls to AI models once, then replay them. Tests become free, fast and repeatable, and a spending limit keeps development costs in check.

![Tapedeck playing back a recorded answer: two turning reels, a time counter and a mark for each piece of the stream](docs/playback.jpg)

Tapedeck is a small proxy between your app and the provider. Your app keeps using the official Anthropic or OpenAI library and only its base address changes.

- **Streams replay exactly.** Every piece is stored with the time it arrived, so you can replay at once or at the original speed.
- **A missing recording explains itself.** You see which field changed, such as `messages[0].content: recorded "hello", received "goodbye"`.
- **The spending limit holds under load.** Each call sets aside its worst-case cost before it is sent, so calls running at the same time cannot pass the limit together.
- **A failed test never replaces a good tape.** When you record again, the new tape is only kept if the test passes.
- **Bad days can be rehearsed.** A replay can answer with a rate limit, an overload, a slow start, a silence or a cut-off stream, and you see whether your app retried, waited or gave up. It costs nothing and repeats exactly.
- **Tapes are readable JSON.** They can be reviewed and compared like code.
- **The dashboard shows each call.** Read the conversation, play back the stream, compare any two calls word by word, or copy one as a `curl` command.

![Two calls compared: both streams on one clock, then what changed in the prompt](docs/compare.jpg)

## Try it for free

Needs Node 24, Go 1.25 and, for the Python tests, Python 3.9 or newer. There are no packaged releases yet.

```sh
npm install
npm run build
npm run demo
```

The demo uses a made-up provider, so it needs no account and costs nothing. Open <http://localhost:4141>.

## Use it while developing

```sh
bin/tapedeck --budget 5
export ANTHROPIC_BASE_URL=http://localhost:4141/anthropic
export OPENAI_BASE_URL=http://localhost:4141/openai/v1
```

| Mode | What it does |
|---|---|
| `auto` | replays what is on the tape and records the rest |
| `replay` | never contacts a provider, for CI |
| `record` | calls the provider every time and replaces the tape |
| `pass` | forwards calls without using tapes |

| Option | What it does |
|---|---|
| `--mode` | one of the modes above, `auto` unless you set it |
| `--tapes` | folder that holds the tapes, `tapes` unless you set it |
| `--tape` | tape for apps that do not open a session, `default` unless you set it |
| `--port` | port to listen on, `4141` unless you set it, or `0` for any free one |
| `--budget` | most to spend in dollars before calls are refused |
| `--speed` | replay speed: `1` is as recorded, and `0`, the default, does not wait |
| `--ignore` | body field to leave out when matching, and it can be given more than once |
| `--upstream` | another provider as `name=url`, reached at `/name`, and it can be given more than once |
| `--prices` | JSON file with the prices of more models |
| `--faults` | make replayed calls fail as providers do, by the name of a scenario from [Rehearse a bad day](#rehearse-a-bad-day) |
| `--seed` | number that decides the faults, so a run can be repeated exactly |

A prices file gives dollars for each million tokens. Only `input` and `output` are needed: cached tokens without a price of their own cost the same as `input`. A pinned version such as `my-model-20260115` costs the same as `my-model` unless it is listed itself:

```json
{
  "my-model": { "input": 3, "output": 15, "cacheRead": 0.3, "cacheWrite5m": 3.75, "cacheWrite1h": 6 }
}
```

If long prompts cost more, add `"longAbove": 200000, "longTimes": 2` to charge twice as much for prompts above 200,000 tokens.

## Use it in tests

After `npm run build`, install the helper for your language in your own project, from the folder that holds Tapedeck:

```sh
npm install --save-dev /path/to/tapedeck/packages/client   # TypeScript, and the tapedeck-tools command
pip install /path/to/tapedeck/python                       # Python, with the pytest plugin
```

Set `TAPEDECK_BIN` to the path of `bin/tapedeck`. Tests use `auto` mode, or `replay` when `CI` is set to anything but `0` or `false`. `TAPEDECK_MODE` overrides both.

**TypeScript**

```ts
import Anthropic from '@anthropic-ai/sdk';
import { Tapedeck } from '@tapedeck/client';

const deck = await Tapedeck.start({ tapes: 'test/tapes' });

test('answers politely', () =>
  deck.withTape('polite', async (tape) => {
    const client = new Anthropic({ baseURL: tape.url('anthropic') });
    // ...
  }));
```

**Python**, where each test gets its own tape:

```python
from anthropic import Anthropic

def test_answers_politely(tape):
    client = Anthropic(base_url=tape.url("anthropic"))
    ...
```

The tape is named after the test, so `tests/test_chat.py::test_answers_politely` uses `tests/test_chat/test_answers_politely`. A name of more than 200 characters, as when a test is given whole prompts, is cut short and ends in a few characters that keep it apart from others. To choose the tape yourself, or to share one between tests, mark the test:

```python
@pytest.mark.tape("shared/greeting", mode="replay")
def test_greets(tape):
    ...
```

In `auto` mode each new answer is saved as soon as it arrives, even if the test then fails, so that you do not pay for it again on the next try. `record` mode saves nothing until the test has passed.

In `record` mode the first test of a run that uses a shared tape replaces it, and the tests after it add their calls to the new recording.

Without pytest, open a session yourself. Like a test, it keeps a new recording only if the block ends well:

```python
from tapedeck import Tapedeck

with Tapedeck("tapes") as deck, deck.session("greeting") as tape:
    client = Anthropic(base_url=tape.url("anthropic"))
    ...
```

**When the app stops making a call**, its recording stays on the tape and nothing says so. Ask for a failure instead with `{ allRecordingsUsed: true }` as the third argument of `withTape`, or with `all_used=True` in the marker:

```python
@pytest.mark.tape("shared/greeting", all_used=True)
def test_greets(tape):
    ...
```

Settings go in the `[pytest]` section of `pytest.ini`, and `--tapedeck-mode` sets the mode for one run:

| Setting | What it does |
|---|---|
| `tapedeck_tapes` | folder that holds the tapes, `tapes` unless you set it |
| `tapedeck_ignore` | body fields to ignore when matching, one on each line |
| `tapedeck_upstreams` | extra providers, one `name=url` on each line |
| `tapedeck_budget` | most to spend in dollars before calls are refused |
| `tapedeck_prices` | JSON file with the prices of more models, which the limit needs for every model it lets through |
| `tapedeck_speed` | how fast streams are replayed: `1` is as recorded, and `0`, the default, does not wait |

## Rehearse a bad day

Providers have bad days: they rate limit, they are overloaded, streams hang or break off. Tapedeck can replay a tape that way, so you find out what your app does before it happens for real. The fault is made up by Tapedeck and nothing is sent to the provider, so a rehearsal is free.

```ts
test('survives a rate limit', () =>
  deck.withTape('polite', async (tape) => {
    const client = new Anthropic({ baseURL: tape.url('anthropic') });
    await client.messages.create(question); // gets 429 twice, then the recorded answer
    const report = await tape.resilience();
    assert.equal(report.recovered, 1);
    assert.equal(report.retries, 2);
  }, { faults: 'rate-limit' }));
```

```python
@pytest.mark.tape("shared/greeting", faults="rate-limit")
def test_survives_a_rate_limit(tape):
    client = Anthropic(base_url=tape.url("anthropic"))
    ...
    assert tape.resilience()["recovered"] == 1
```

| Scenario | What happens |
|---|---|
| `rate-limit` | the first call gets 429 with `Retry-After: 1` twice, then its answer |
| `overloaded` | the first call gets 529 from Anthropic, or 503 from OpenAI, twice |
| `outage` | every call gets 500, every time |
| `slow-start` | the first byte of the first call is held back for 2 seconds |
| `stalled-stream` | the first call goes silent for 2 seconds part way through |
| `cut-stream` | the connection of the first call breaks part way through |
| `bad-day` | about half the calls get one of the above, chosen by the seed |

The errors have the status, headers and body that the provider sends, so the official libraries treat them as the real thing. Each call is counted once, however often it is retried.

For other cases, write rules. This one fails the second call three times and cuts the fourth after two pieces:

```ts
{ faults: { rules: [
  { call: 2, fault: 'overloaded', times: 3 },
  { call: 4, fault: 'cut', after: 2 },
] } }
```

A rule takes `call` (a number or `"all"`), `fault` (`rate_limit`, `overloaded`, `server_error`, `slow_start`, `stall` or `cut`), `times` (a number or `"always"`), `retryAfter` in seconds for a rate limit, `delayMs` for a slow start or a stall, and `after` for a stall or a cut. Rules can be combined with a scenario, and then they come first. `retryAfter` and `delayMs` can also be set once for the whole plan, as in `{ scenario: 'rate-limit', retryAfter: 0 }`.

**The same seed gives the same faults.** If you do not choose a seed, Tapedeck chooses one and prints it with the failure:

```
Tapedeck injected faults (bad-day) with seed 48213. Set TAPEDECK_SEED=48213 to get the same ones again.
```

In pytest, `--tapedeck-faults=bad-day` gives every test that uses a tape a bad day, and `--tapedeck-seed=48213` repeats one. Without tests, start the proxy with `bin/tapedeck --mode replay --faults bad-day --seed 48213`.

The dashboard marks each call that got a fault and says what the app did next: retried and after how long, waited, hung up or gave up. Open such a call to see every attempt in order. Each run gets a summary under Rehearsals.

Only calls that are answered from tape get a fault. In `auto` mode a call that still has to be recorded goes to the provider as usual, and `record` and `pass` modes have no faults at all.

**Before you commit tapes**

```sh
npx tapedeck-tools check test/tapes        # secrets, email addresses, recorded errors
npx tapedeck-tools show polite.tape.json   # read the conversations
npx tapedeck-tools diff old.json new.json  # what changed between two recordings
```

`check` also takes a list of tapes, so a commit hook can give it only the ones that changed. It ends with 1 if it found a problem.

## How requests are matched

A request matches a recording when its method, path and JSON body are the same. Field order and spacing do not matter. A form upload, such as a file or audio, matches when its fields and contents are the same. Use `--ignore metadata.user_id` for fields that change on every run. If a request was recorded several times, a session gets the answers in order and then keeps getting the last one.

Every response says where it came from in its `X-Tapedeck` header: `live` from the provider, `replay` from a tape, `fault` for a fault that Tapedeck made up, and `refused` when Tapedeck stopped the call itself, for want of a recording or because of the spending limit. A test can read it to be sure that nothing reached the provider.

## How it is built

| Part | Language | Why |
|---|---|---|
| `packages/client` | TypeScript | test helper, tape reader, comparison and command-line tools |
| `packages/dashboard` | TypeScript, React | shares its reading and comparison code with the client |
| `proxy` | Go, standard library only | many streams at once, and one file to run |
| `python` | Python, no dependencies | a pytest plugin |

The dashboard is compiled into the Go program.

## Security

- API keys are passed on and never stored. Request headers are not written to tapes.
- Common kinds of key are removed from request and response bodies. A key the model streams in several pieces gets past this, so `tapedeck-tools check` joins the pieces and looks again. Neither can recognise every secret.
- The proxy only listens on your own computer. It refuses other hostnames and other websites, and does not follow redirects, which could carry your key elsewhere.

## Limits

- Prices are built in for four current Claude models. Add others with `--prices`. With a spending limit set, calls to a model without a known price are refused, and so are calls that do not set a maximum output. A model that makes no text, such as one for embeddings, passes once its `output` price is `0`.
- The worst case counts every byte sent as a token, so a call that holds a picture or a file sets aside far more than it will cost. What it did not use is free again when it ends.
- The limit covers text. Files the provider fetches itself, such as images given as links, and extra fees for tools the provider runs are not counted.
- The price of a call you cancel is not known, so its worst case is counted.
- A stream from OpenAI's chat completions only reports its tokens when the request sets `stream_options: { include_usage: true }`. Without that its price is not known either, and the worst case is counted.
- Tapes hold whole prompts and answers. Check them for personal data before sharing them.
- With faults, a request that is sent again while its first attempt has no answer counts as a retry. Two identical requests sent at the same moment are therefore seen as one call and its retry.
- WebSocket and realtime APIs are not supported.
- One proxy should own a tape folder at a time. Tests that run side by side in several processes, as with `pytest-xdist` or Node's test runner, have a proxy for each process. That is safe while every test has a tape of its own, but record tapes that tests share in one process. The spending limit then counts for each process, not for all of them together.
- Windows is untested.

## Development

```sh
python3 -m venv python/.venv && python/.venv/bin/pip install pytest==8.4.2
npm run check
```

MIT licence.
