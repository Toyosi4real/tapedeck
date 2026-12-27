# Tapedeck

Record your app's calls to AI models once, then replay them. Tests become free, fast and repeatable, and a spending limit keeps development costs in check.

![Tapedeck playing back a recorded answer: two turning reels, a time counter and a mark for each piece of the stream](docs/playback.jpg)

Tapedeck is a small proxy between your app and the provider. Your app keeps using the official Anthropic or OpenAI library and only its base address changes.

- **Streams replay exactly.** Every piece is stored with the time it arrived, so you can replay at once or at the original speed.
- **A missing recording explains itself.** You see which field changed, such as `messages[0].content: recorded "hello", received "goodbye"`.
- **The spending limit holds under load.** Each call sets aside its worst-case cost before it is sent, so calls running at the same time cannot pass the limit together.
- **A failed test never replaces a good tape.** New recordings are only kept if the test passes.
- **Tapes are readable JSON.** They can be reviewed and compared like code.
- **The dashboard shows each call.** Read the conversation, play back the stream, and compare any two calls word by word.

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

A prices file gives dollars for each million tokens. Only `input` and `output` are needed:

```json
{
  "my-model": { "input": 3, "output": 15, "cacheRead": 0.3, "cacheWrite5m": 3.75, "cacheWrite1h": 6 }
}
```

If long prompts cost more, add `"longAbove": 200000, "longTimes": 2` to charge twice as much for prompts above 200,000 tokens.

## Use it in tests

Set `TAPEDECK_BIN` to the path of `bin/tapedeck`. Tests use `auto` mode, or `replay` when `CI` is set. `TAPEDECK_MODE` overrides both.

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

The tape is named after the test, so `tests/test_chat.py::test_answers_politely` uses `tests/test_chat/test_answers_politely`. To choose the tape yourself, or to share one between tests, mark the test:

```python
@pytest.mark.tape("shared/greeting", mode="replay")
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

**Before you commit tapes**

```sh
npx tapedeck-tools check test/tapes        # secrets, email addresses, recorded errors
npx tapedeck-tools show polite.tape.json   # read the conversations
npx tapedeck-tools diff old.json new.json  # what changed between two recordings
```

## How requests are matched

A request matches a recording when its method, path and JSON body are the same. Field order and spacing do not matter. Use `--ignore metadata.user_id` for fields that change on every run. If a request was recorded several times, a session gets the answers in order and then keeps getting the last one.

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

- Prices are built in for four current Claude models. Add others with `--prices`. With a spending limit set, calls to a model without a known price are refused, and so are calls that do not set a maximum output.
- The limit covers text. Files the provider fetches itself, such as images given as links, and extra fees for tools the provider runs are not counted.
- The price of a call you cancel is not known, so its worst case is counted.
- Tapes hold whole prompts and answers. Check them for personal data before sharing them.
- WebSocket and realtime APIs are not supported.
- One proxy should own a tape folder at a time.
- Windows is untested.

## Development

```sh
python3 -m venv python/.venv && python/.venv/bin/pip install pytest==8.4.2
npm run check
```

MIT licence.
