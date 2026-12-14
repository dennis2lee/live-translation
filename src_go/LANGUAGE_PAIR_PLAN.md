# Language pairs — design

Status: design, revised after two red-team rounds (Fable); see the
round sections at the end — round two's decisions override the text above
them where they differ. Target release: 1.18.0.

## The request

Add Gujarati and Spanish as translation languages, and make the two number
keys configurable. Today `1` is Korean→English and `2` is English→Korean, fixed
in code. A new **Translation** tab in Preferences chooses two languages and
which direction each key gives — so `1` can be Korean→Spanish and `2`
Spanish→Korean. If words alone make the tab hard to follow, a picture may show
it.

## What a "direction" is

Unchanged, and the root of every rule below: the Live API's
`TranslationConfig` has **no source-language field** (CLAUDE.md, "Verified
environment"). The model detects what is spoken. A direction is therefore a
*target* language plus a label. "Korean→Spanish" sends `target=es`; if the
speaker switches to English, the captions are still Spanish. The tab must say
this in one line, because a user who sets Korean→Spanish and then hears
English translated into Spanish will otherwise think the setting failed.

## Measured (2026-12-13)

New spike `spikes/l2_languages`: streams a fixture through the **real
translator**, either provider, and prints both transcripts. Fixtures: the
Korean `ko_fixture.wav`; Spanish synthesized with macOS `say -v Mónica` from a
translation of the same script; Gujarati recorded from Gemini's own Gujarati
output (macOS has no Gujarati voice) and converted to 16 kHz mono. Audio is
never committed (`.gitignore`: "Never commit key material or captured
audio"), so what is committed is the means to remake it: `es_script.txt`
(regenerated with `make_tts_fixture.py --voice Mónica`, the command in its
header) and `gu_script.txt` (the `v3_voiceid` + `afconvert` commands, and
OpenAI's transcription of what the recording says — a fresh run is a
different recording). The runs go into `spikes/RESULTS.md`. The Spanish
measurements above used a first version of the audio without the
generator's 0.6 s sentence gaps; the committed script reproduces the words,
not those exact samples.

"Correct" below means: the right script, the figures (14%, 8.3%, 50%) carried
over, and a machine back-reading that matches the source. **No Gujarati
reader has checked any of it**; the release notes say so.

| Provider | Into Spanish | Into Gujarati | From Spanish | From Gujarati |
|---|---|---|---|---|
| Gemini | correct | Gujarati script, figures right; unchecked by a reader | heard and translated correctly | **transcribed as Marathi in Devanagari**; translation to Korean mostly right, to Spanish often wrong |
| OpenAI | correct | **works but undocumented**; several misspelt words | heard and translated correctly | transcribed in Gujarati script (first words Devanagari); translation errors ("આજે", today, became a name) |

Documentation agrees in part. Gemini's table lists `gu` and `es` (bare codes;
no input/output split). OpenAI lists 13 output languages, Spanish among them
and **Gujarati not** — Gujarati is listed only as an input language.

Consequences:

- Spanish is a full language on both providers.
- Gujarati as a **target** is good on Gemini, off-label on OpenAI.
- Gujarati as a **source** is weak on both, from one synthetic fixture —
  and the fixture is Gemini's own synthetic voice, so "weak" is confounded
  with the fixture. A real speaker may do better or worse. The
  source line (Behaviour → show source text) may show Devanagari for Gujarati
  speech on Gemini. Nothing the client can fix: there is no source field to
  pin. Said in the release notes, not hidden.

Rendering, measured with the software painter (same go-text shaping as GL):
Gujarati draws correctly — vowel sign `િ` reordered before its consonant,
conjuncts `સ્ત`, `ગ્ર` joined — **in the built-in font**, through the system
font fallback that already supplies Hangul (Gujarati Sangam MN / Kohinoor
Gujarati on macOS). Spanish accents and `¿` draw in the built-in font. Windows
has Nirmala UI with Gujarati; not run there.

## Languages

A table in `config`, the one place a language is defined:

```go
type Language struct {
    Code  string // bare BCP-47, what the API takes: "es"
    Name  string // English name for menus and the tab: "Spanish"
    Short string // overlay label part: "ES"
}

var Languages = []Language{
    {"ko", "Korean", "KO"},
    {"en", "English", "EN"},
    {"es", "Spanish", "ES"},
    {"gu", "Gujarati", "GU"},
}
```

Four, not Gemini's 70. Each language added is a claim that it works, and
CLAUDE.md's standing rule is that claims are measured. Adding one later is a
row in this table plus an `l2_languages` run on both providers.

Names are English: UI strings are English (language policy), and an English
name renders in every font. No native names (`ગુજરાતી`) in menus — the main
menu on macOS is drawn by AppKit, not Fyne, but the in-window menu on Windows
is Fyne.

`OpenAIOutput bool` per language records whether OpenAI documents it as an
output language: true for ko, en, es; false for gu. Used only for the note
below, never to block.

## Settings

Two new fields, the pair as **key 1's direction**:

```go
// KeyFrom and KeyTo are key 1's direction; key 2 is the reverse.
KeyFrom string `json:"key_from"` // default "ko"
KeyTo   string `json:"key_to"`   // default "en"
```

Key 1 sets `TargetLanguageCode = KeyTo`; key 2 sets it to `KeyFrom`. Defaults
reproduce today's bindings exactly, so a settings file written by 1.17.0 loads
with no change in behaviour — no migration step.

Why not "language A, language B, and a radio for which way key 1 goes": that
is three controls holding two bits of information, and the radio's labels
would have to rewrite themselves whenever A or B changed. From/To for key 1,
with key 2 drawn as the reverse, is two controls and a swap button.

Validation, where `Settings` is already normalised (`Clamped()`, which runs on
load and on every `update`):

- a code not in `Languages` → the default pair (ko, en);
- `KeyFrom == KeyTo` → the default pair.

Codes are compared lower-cased and trimmed, as `DirectionForTarget` does
today, so an old file holding `"EN"` or `" en"` still labels `KO→EN` (R1-11).
No log line: `Clamped` runs on every update and would repeat it (R1-15).

`TargetLanguageCode` stays the active direction and is **not** forced into
the pair on load: a hand-edited or older file holding `"ja"` keeps working,
labelled `→JA` as today (`DirectionLabelFor`'s fallback).

`config.Direction` (`ko2en`/`en2ko`) and its three maps go. What replaces
them is computed from the settings:

```go
func (s Settings) KeyTarget(key int) string        // 1 → KeyTo, 2 → KeyFrom
func (s Settings) DirectionLabel() string          // "KO→ES", from the active target
func (s Settings) DirectionMenuText(key int) string // "Korean→Spanish"
```

`DirectionLabel` for an active target equal to `KeyTo` is `FROM→TO`; equal to
`KeyFrom` is `TO→FROM`; otherwise `→XX`. No spaces around the arrow
(CLAUDE.md).

## The Translation tab

Placed second, after API: the provider chosen there decides one note here.

```
 Key 1   [ Korean   ▾ ]  →  [ Spanish  ▾ ]   [ ⇄ Swap ]

 ┌──────────────────────────────────────────────────────┐
 │  ┌───┐                                               │
 │  │ 1 │   Korean  ━━━━━━━━━━▶  Spanish                │
 │  └───┘                                               │
 │  ┌───┐                                               │
 │  │ 2 │   Spanish ━━━━━━━━━━▶  Korean                 │
 │  └───┘                                               │
 └──────────────────────────────────────────────────────┘

 The language spoken is detected, not chosen: each key sets the language
 the captions come out in.

 OpenAI does not list Gujarati as an output language. It translated into
 Gujarati in a test, with spelling mistakes.          (only when relevant)
```

- **The picture is drawn, not an image file.** Key caps are rounded
  rectangles with the digit; the arrow is a `canvas.Line` plus a filled
  triangle (a raster or polygon), never the `→` glyph at a large size. It is
  rebuilt whenever either Select or Swap changes, so the picture is always
  the setting. A static image could show only the default pair.
- Language names in the picture are `canvas.Text` in the theme font; all four
  names are ASCII.
- **Choosing the same language in both Selects swaps them** rather than
  showing an error: picking Korean as To while From is Korean means "I want
  Korean on the other side", and a swap is the one reading that keeps the
  pair valid. No state where the dialog holds an invalid pair.
- **One setter, guarded** (R1-8). Fyne's `Select.SetSelected` fires
  `OnChanged` unconditionally (`widget/select.go`, `updateSelected`), so a
  swap that sets the other Select re-enters, and `showFields` setting From
  then To passes through From == To. The state lives only in
  `p.working.KeyFrom/KeyTo`; `setPair(from, to)` sets both Selects, the
  picture and the note under a re-entrancy flag, and the callbacks compute
  the new pair from the working copy and call it. `showFields` calls it on
  `KeyFrom`/`KeyTo`, and refreshes the note on `Provider`. The tab guards on
  nil like `appearanceWidgets`, since a refresh can reach it before it is
  built.
- **The picture marks the active key** — the row whose target is `T` is
  drawn in the accent colour — so "I changed key 1 but key 2 is the one
  running" is visible (R1-12).
- The OpenAI note appears when the provider (working copy, so it follows the
  API tab before Apply) is OpenAI **and** either language has
  `OpenAIOutput == false`. It never disables a choice: Gujarati output was
  measured to work there.
- Every label sets `Wrapping` (CLAUDE.md, Preferences).

### Dialog width

Nine tabs do not fit 600 px. The first measurement resized a bare `AppTabs`
(ninth tab in the "…" overflow at 600, all nine visible at 640), but a dialog
lays its content out `padWidth` (32 px) narrower (`dialog/base.go`), so the
real edge is ~672 px of dialog (R1-6). `prefsWidth` becomes **720**, and the
number is decided by a test, not by this paragraph:

- the tab list exists **once**, `p.tabItems()`, used by `show()` and by every
  size test (R1-7: three hand-copied lists meant a new tab in `show()` alone
  left the size tests measuring eight);
- the new test opens the real `p.dialog` at `prefsWidth`, lays it out, and
  asserts every tab button is in the bar (not in the overflow) at
  `p.tabs.Size().Width`;
- a near-miss proves the test can fail: the same check with the ninth tab's
  title lengthened until it no longer fits must report overflow.

`TestTheAssembledTabsFitTheDialog` compares `AppTabs.MinSize`, which does not
include the bar's full width; it stays, for height.

### Apply

In `collect()`, and **only when `KeyFrom`/`KeyTo` differ from the pair now
in force, `p.win.settings`** (R2-1: the working copy already holds the new
pair by then) (red team R1-2: otherwise a hand-edited
`ja` target is reset by changing the font size, and the rule must never sit
in `Clamped()`, which runs on every `update`):

- the active target `T` is in the new pair → `T` is kept; only labels change.
  No restart.
- `T` is not in the new pair → `T = KeyTo'` (key 1's new target), which is a
  `TargetLanguageCode` change and restarts the session through the existing
  `sessionNeedsRestart` path.

When an Apply moves `T`, the Output tab's voice list must follow (R1-4):
`apply()` does not go through `showFields`, and until now the dialog never
moved `T`. So `apply()` stores any unapplied voice choice under the old
language, then calls `loadVoices(next.TargetLanguageCode)`.

Whenever the *label* changes — `T` kept but the pair around it changed — the
direction hint is re-announced and the transcript gets a `NoteDirection`
(R1-12); today both fire only when `T` changes.

**Cancel** must restore a pair and a target that belong together (R1-3,
R2-5). `adoptExternal` copies a key press made while the dialog is open into
`p.original`, so Apply es→gu, press 2 (T=es), Cancel would otherwise restore
ko/en with T=es. Rule: `adoptExternal` copies `TargetLanguageCode` into
`p.original` only while the pair in force equals `p.original`'s pair. Key
presses before any pair-changing Apply are kept by Cancel; those after it are
undone with it.

The pair fields themselves are **not** in `sessionNeedsRestart`: a pair
change that keeps `T` must not punch a hole in the audio (CLAUDE.md,
adaptive session prep: "every option that reaches a running session must
stay out of it").

Cancel restores the original pair along with everything else — the window's
existing revert covers any `Settings` field.

## Keys and menus

- Runes `1` and `2` call `SetDirectionKey(1|2)` → `SetTarget(KeyTarget(n))`.
  The existing early return for "already this target" (re-announce only)
  stays.
- Translate menu → Direction: two items, `"%s (1)"` and `"%s (2)"` with
  `DirectionMenuText`. Not rebuilt: the existing `sync()` sets each item's
  `Label` and `Checked` from the settings, and `MainMenu.Refresh()` already
  re-sets the native menu (`m.status.Label` changes at runtime the same way)
  (R1-11). `m.directions` is keyed by key number, not `config.Direction`.
- The direction hint under the box and the transcript's `NoteDirection` use
  `DirectionLabel`.

## What else language touches

Each item checked against the code; each gets a test.

1. **Sentence end in Gujarati — a bug the new language exposes, and an
   old one in Korean.** `endsWithAbbreviation` trims a word with `!IsLetter
   && !IsDigit` and calls a one-rune letter an initial. Gujarati vowel signs
   are `Mn`/`Mc`, so `છે.` ("is" — the commonest sentence ending in the
   measured output) trims to `છ` and reads as `J.`. Measured:
   `looksFinished("સમગ્ર વેચાણ 14% વધ્યું છે.")` is **false**. The red team
   (R1-1) found the same rule already fails Korean: `해.`, `돼.`, `네.` are one
   syllable, one rune, one letter. Fix: marks are kept as part of the word
   (`unicode.IsMark` in the trim), and an initial is **one letter that has
   case** (`IsUpper || IsLower || IsTitle`) — R2-3: upper-case only would
   have split Spanish `3 p. m.` and lettered lists. English and Spanish
   behave exactly as today; Hangul and Gujarati, which have no case, end the
   sentence on a one-syllable last word. Tests: `છે.`, `છ.`, `해.` end; `J.`,
   `(Dr.`, `a las 3 p.` do not.
2. **Warm handover's sentence match.** `bigrams` keeps only letters and
   digits, so Gujarati lost its vowel signs before the Dice score. Fix: keep
   marks, and NFC-normalise first (`golang.org/x/text/unicode/norm`;
   `golang.org/x/text` v0.40.0 is already in `go.mod`, indirect), so a decomposed
   `más` from one session matches a composed one from the other (R1-9).
   **Measured** on two independent sessions per provider over the same 50 s
   (sentences split on `.?!`; "same" = each sentence's best match in the
   other session, "unrelated" = all non-adjacent pairs):

   | | same p10 | same median | unrelated p90 | unrelated max |
   |---|---|---|---|---|
   | Gemini gu, letters only | 0.42 | 0.88 | 0.20 | 0.28 |
   | Gemini gu, with marks | **0.53** | 0.93 | 0.21 | 0.34 |
   | Gemini es | 0.48 | 0.86 | 0.40 | 0.43 |
   | OpenAI gu, with marks | 0.17 | **0.40** | 0.19 | 0.27 |
   | OpenAI es | 0.48 | 0.74 | 0.38 | 0.46 |

   0.5 still separates Gemini Gujarati. Spanish's unrelated pairs reach 0.46
   — function words (`de`, `la`, `el`) are shared everywhere — so its margin
   is thin; a false match switches a sentence early. OpenAI's Gujarati
   sessions disagree so much (median 0.40) that a pause match will rarely
   happen and its handover will mostly fall back to the deadline. Neither is
   re-tuned: the threshold is per-provider-agnostic by design, the samples
   are 9–11 sentences, and both are reported as known costs. Tests place a
   near-hit and a near-miss on either side of 0.5 with Gujarati text (R1-9),
   not just "same scores above unrelated".
3. `endsSentence` (handover) and `SentenceEnders` (buffer): Gujarati output
   used `.` in every measured sentence; Spanish `.?!` with leading `¿¡`.
   Devanagari `।` appeared only in OpenAI's *source* transcript. No change to
   the enders; a test pins Gujarati and Spanish sentence ends. **Spanish
   abbreviations** join the list (R1-10): `sra`, `srta` — "La Sra." must not
   settle a two-word fragment, for the reason `dr` is there (`sr` is already
   in it). Not `ud`/`uds` ("Gracias a Ud." ends sentences — R2-13) nor `etc`,
   for the list's own stated reason. Known cost: Gujarati `ડૉ.` (Dr.) is two
   runes and so ends a sentence.
9. **Wrapping a word wider than the box** breaks it between runes
   (`geometry.go`), which can split a Gujarati consonant from its vowel sign
   (dotted circle) or a conjunct after its virama (visible halant). Only at
   large sizes in a narrow box. Fix (R1-13, R2-9): break between **clusters**
   — a base rune plus following marks, ZWJ/ZWNJ, and a virama (canonical
   combining class 9) joined to the next consonant — measured whole; a line
   never exceeds `maxWidth` unless one cluster alone does.
10. `DisplayHistoryFactor` (8) was measured on Korean and English rune
    widths; Gujarati's marks raise the rune count per row. Not re-measured;
    stated as such (R1-14).
4. The digit guard (`unicode.IsDigit`) accepts Gujarati digits. Measured
   output used ASCII digits. If one session writes `૧૪` and the other `14`,
   the guard rejects the pair — which only means waiting for the next pause.
   Known, not fixed.
5. **Local voices** are already per target language (`SpeechVoices`,
   `VoiceFor`). macOS has Spanish voices (Mónica, Eddy …) and no Gujarati
   one; SAPI has none of either by default. With target `gu` and a local
   voice wanted, the Output tab shows its existing "No voices are installed
   for GU" — expected (R1-16). `sampleFor` (SAPI only; macOS voices carry
   their own) gains Spanish and Gujarati sentences.
6. The caption-font menu lists families that "can show English or Korean"
   (`fonts.Families`). Gujarati comes from fallback, measured to work with
   the built-in font. Not widened: a Gujarati-only family in that list would
   be a family with no Latin, which draws English captions from fallback
   instead. Noted. Fallback was measured with the built-in font only; with a
   chosen family (Apple SD Gothic Neo, say) it is checked in the same render
   test (R1-17).
7. `transcript` writes the target code as given; no change.
8. Vocabulary lists are by role (spoken / captions), not by language; no
   change. Their labels say "spoken language" and "captions", not Korean and
   English.

## Rules this must keep

- `TargetLanguageCode` is a bare code; every code in `Languages` is bare and a
  test pins it.
- No spaces around `→` in any UI string, the picture's labels included.
- `fyne.Do` for UI from other goroutines (nothing here runs off the UI
  goroutine).
- No dialogs while translating; the OpenAI note lives in the tab.
- `sessionNeedsRestart` gets no new field.
- Keys tested through the canvas's own handlers (`keys_test.go`), with a pair
  other than the default — a test with ko/en would pass with the old fixed
  bindings.

## Tests

- `config`: defaults are ko→en; `KeyTarget`; `DirectionLabel` for key 1's
  target, key 2's target, and a foreign target; validation of unknown codes
  and `KeyFrom == KeyTo`; every `Languages` code is bare (`!strings.ContainsAny(code, "-_")`).
- Keys: with pair ko→es, `1` sets `es`, `2` sets `ko`, through
  `OnTypedRune`.
- Menu: item labels after a pair change; checkmark follows the target.
- Tab: same-language pick swaps; Swap swaps; the picture's texts follow the
  Selects; the OpenAI note shows for gu + OpenAI and hides otherwise, and
  follows a provider change in the working copy.
- Apply: pair change keeping `T` does not restart and re-announces the
  label; pair change dropping `T` sets `T = KeyTo'` and restarts; **pair
  unchanged with a foreign `T` (`ja`) keeps `T` and does not restart**;
  Apply es→gu, press 2, Cancel → ko/en with the opening `T`; an Apply that
  moves `T` reloads the Output tab's voice list for the new target.
- Tab: after an external Reset the widgets match `Default()`; setting From
  and To in either order through the callbacks never leaves From == To.
- Width: the real dialog at `prefsWidth` shows every tab in the bar, with
  the near-miss described above; size tests use `p.tabItems()`.
- Buffer: `છે.`, `છ.`, `해.` end a sentence; `J.`, `(Dr.`, `La Sra.` do not;
  Spanish `¿…?` does. The caption-buffer fuzz test still passes.
- Handover: Gujarati near-hit above 0.5 and near-miss below, built from real
  caption pairs; NFC and NFD `más` score as equal.
- Wrap: a Gujarati word wider than the box never breaks before a mark.
- Render: Gujarati and Spanish captions in the built-in font and in a chosen
  family; the image has ink and no notdef boxes (checked by comparing against
  a render of U+25CC / notdef — method to be fixed in implementation).
- Mutation run over the new code, as for 1.15.0.

## Not in scope

- More languages than four.
- Choosing the source language: the API has no field for it.
- Two independent directions per key (e.g. 1 = KO→EN, 2 = KO→ES). The red
  team argued for it (R1-5): since a key is really just a target, a Korean
  speaker serving two audiences would want it. The user's request is
  explicit the other way — "choose two languages, e.g. Korean and English,
  and choose which direction keys 1 and 2 give", with the example 1 =
  Korean→Spanish, 2 = Spanish→Korean — so the pair model stays, and the
  alternative is offered to the user in the report rather than built.
- Native-script language names.

## Red-team round one (Fable)

Seventeen findings. Taken into the text above, by number:

- **Blockers.** R1-1 (initial rule fixes Gujarati *and* Korean), R1-2 (pair
  rule only on a pair change, never in `Clamped`), R1-3 (Cancel restores the
  opening target), R1-4 (voice list follows an Apply that moves the target).
- **Should-fix.** R1-6 (width measured inside the dialog, 720), R1-7 (one tab
  list), R1-8 (one guarded setter), R1-9 (marks + NFC, measured Dice table,
  near-hit/near-miss tests), R1-10 (Spanish abbreviations), R1-11 (menu labels
  through `sync`, case-insensitive codes), R1-12 (re-announce on a label
  change; active key highlighted).
- **Nits.** R1-13 (no break before a mark), R1-14 (history factor not
  re-measured), R1-15 (no log in `Clamped`), R1-16 (no Gujarati voice is
  expected), R1-17 (fallback checked with a chosen family).
- **Honesty.** Fixtures and runs committed; "correct" narrowed to what was
  actually checked; the width numbers replaced by a test.
- **Not taken.** R1-5, the independent-keys model — see "Not in scope".

## Red-team round two (Fable)

Sixteen findings, all taken. Where they change the text above, it has been
edited; the rest are here.

- **R2-1 (blocker)** — the Apply rule compares with `p.win.settings`. A second
  Apply with the same pair is a no-op (tested).
- **R2-2 (blocker)** — the direction announcement has one home:
  `applySettings` fires the hint and `NoteDirection` when
  `old.DirectionLabel() != next.DirectionLabel()`, idle or running; the
  copies in the restart block and in `SetDirection`'s idle branch go.
  `SetDirection` keeps only its "same target, re-announce" early return.
  Tests: fires on a pair change that keeps T, on a key press, idle and live;
  not on an Apply that leaves the label alone, not at startup; the
  transcript gets one note per change, not two.
- **R2-3** — initial = one cased letter (edited above).
- **R2-4** — `join` (buffer) never inserts a space before a mark, and `¿ ¡`
  join the opening characters. Fragment boundaries for es and gu are
  measured with `l2_languages` (a `-fragments` flag prints each fragment
  quoted) and recorded; a test pins a Gujarati fragment beginning with a
  vowel sign.
- **R2-5** — `openedTarget` dropped; `adoptExternal` rule (edited above).
  The five-step order from the finding is a test.
- **R2-6** — `p.targetAfterApply()` is the one rule for "the target the next
  Apply will leave in force". The picture highlights that key's row in the
  accent colour **and** bold with a "▶" marker drawn as a shape (not colour
  alone), and redraws on `setPair`, on an external `TargetLanguageCode`
  change, and after `apply()`.
- **R2-7** — `setPair` stores the current voice choice under `voiceTarget`
  and calls `loadVoices(targetAfterApply())`, so choosing a Spanish voice
  needs one Apply, not two. `apply()` reloads only if `voiceSelect != nil`
  and the target moved.
- **R2-8** — fixture paths corrected (repo-root `spikes/fixtures/`, wav not
  committed by policy). The Gujarati recording cannot be reproduced
  exactly; said in `gu_script.txt` and RESULTS. Writing RESULTS is an
  implementation checklist item.
- **R2-9** — cluster wrapping (edited above); tests assert every line ≤
  `maxWidth` and no break after a virama.
- **R2-10** — `openPrefs` (`prefs_test.go`) uses `p.tabItems()` too.
- **R2-11** — the width test opens the real dialog (`w.OpenPreferences()`),
  asserts `p.tabs.Size().Width > 0` first, and reads overflow from the bar's
  action button through `test.WidgetRenderer` (no public API); near-miss
  required.
- **R2-12** — the tab keeps the user's name "Translation"; the dialog is
  720 px. The caption window's own minimum width against 720 is checked in
  implementation.
- **R2-13** — `ud`/`uds` dropped (edited above).
- **R2-14** — `Clamped` rewrites `KeyFrom`/`KeyTo` to the table's `Code`
  (lower-case, trimmed); a test sends `"ES "` and reads `"es"` back.
- **R2-15** — arrowing through a Select past the other side's language swaps
  the pair. Valid, and the picture shows it at once; tested so it is a
  decision, not an accident.
- **R2-16** — OpenAI Gujarati handover cost stated: mostly a deadline switch,
  with up to `HandoverMaxWait` (45 s) of two billed sessions and a switch
  that may land mid-sentence, about once per 50-minute session.

## Implementation notes

- The plan kept `unicode.IsMark` in `endsWithAbbreviation`'s trim. A mutation
  run showed it changed nothing once an initial had to be a cased letter, and
  it made a decomposed `É.` stop reading as an initial, so it was taken out.
- A redundant `refreshPairPicture` after Apply was removed: before and after
  Apply `targetAfterApply` gives the same answer (mutation run, equivalent).
- The width is 720 as planned. A caption window narrower than that clamps
  the dialog and the tab bar overflows into "…" — as before below 600.

## Red-team round three (Fable, on the implementation)

- **R3-1 (bug)** — Reset while the dialog was open: `showFields` → `setPair`
  saved the picker's voice under the old target before the voice block's
  "Reset wins" guard, so Apply wrote `es=Monica` back. Fixed with
  `movePair(…, keepVoice)`, `false` when `SpeechVoices` changed; pinned with a
  near-miss that keeps an unapplied pick when nothing reset it.
- **R3-2 (bug)** — the OpenAI note was 0x0 on the visible tab: `Show()`
  refreshes the label, not its VBox. The tab's box is refreshed now; the
  test opens the real dialog and checks the size.
- **R3-3** — `join` spaced after a virama or ZWJ (`સ્ ત્રી`). Fixed.
- **R3-4** — Spanish `p. m.` / `a. m.` never ended a sentence. Fixed for
  those two; other one-letter endings ("siglo X.") keep waiting for the idle
  timer, as "Plan B." always has.
- **R3-5** — a hand-edited `"EN"` target was no longer repaired by key 1.
  `Clamped` respells a known target.
- Held under a 300-round state fuzz (selects, Swap, keys, Apply, Reset,
  Cancel): never From == To, target always a key, Selects/picture/voice
  target/menus consistent. Not verified: the native macOS menu relabelling
  on `MainMenu.Refresh`, and the GL driver for R3-2.

