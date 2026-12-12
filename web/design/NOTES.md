# Base design packet

Source: Magic Patterns project "Sandtrap platform status page",
<https://www.magicpatterns.com/os/7sbkZS4eKVFygNbmmiEhGX>, frame "Status Page".

| File | What it is |
| --- | --- |
| `healthy-desktop.png` | All healthy, desktop 1280 (top of page) |
| `degraded-desktop.png` | backend.loki degraded, desktop 1280, full page |
| `unhealthy-mobile.png` | postgres.connection and postgres.schema unhealthy, mobile 390, full page |
| `unreachable-desktop.png` | Controller unreachable, desktop 1280 |
| `reference.tsx` | The prototype's source (React + Tailwind v4). Reference only: read it for structure and copy, do not import it |
| `theme.css` | The colour and font tokens as plain CSS variables |

## Structure

1. Header on a white surface: small "Sandtrap" label, `h1` "Platform status", a "Refresh" link on the right that reloads the page.
2. Overall banner, max width ~1024px centred: thick left border and soft background in the state colour; a dot plus the label (Healthy / Degraded / Unhealthy) in large text; a summary sentence:
   * healthy: "All 14 checks are passing."
   * otherwise: "N of M checks is/are failing: name, name." then "A critical check is failing." (unhealthy) or "No critical checks are affected." (degraded)
   * a row of "Checked <time>" and "Controller <version in mono>". Time format `07 Dec 2026, 04:30 UTC`.
3. "Checks" section: a table with columns Check, Status, Latency (right-aligned), Message. One `tbody` per group in the order Controller, Postgres, Kubernetes, Backend, each led by a group label plus "N healthy" or "N of M failing". Check names in mono; a bordered "Critical" tag after critical names; message shows "—" when ok. Failing rows get the soft state background and a coloured left border.
4. Mobile (< 768px): the table becomes stacked cards with "Status / Latency / Message" labels; message row only when failing.
5. Unreachable: replaces the banner and the table with a white card, red left border, `role="alert"`: "Status unknown", heading "Controller unreachable", explanation, "Response 502 · controller unreachable", "Attempted <now>", and "Refresh to try again."

## Differences between the design and the brief

`../README.md` (the data contract) wins where they differ:

* The prototype hard-codes its checks and latencies. Render the data from `/api/status`, not the prototype's numbers.
* The prototype uses CSS `text-transform: capitalize` on group labels. Write the label text as `Controller`, `Postgres`, `Kubernetes`, `Backend` in the DOM.
* Add the `data-testid` and `data-*` attributes the brief requires.
* In the unreachable state there is no `checked_at`; show the time of the attempt.
