## What differs in gobird

The page engine is Ladybird, not Chromium, on Linux. The API above is ego's own SDK. Known gaps:

- **Iframes from another site** work in `snapshot()` and by ref, but code that you run in one sees its elements and not the variables of its own scripts.
- **Code that never ends** is stopped by loading the page again, so what was typed in it is lost, also in other tabs of that site.
- **A page that is still arriving** shows nothing until about 1.4 kB of it is there. Scripts that need elements wait for that, up to 5 s.
- **Numpad digits**, as in `keyboard.press("Numpad1")`, report the code of the key they stand for (`End`).
- **`waitForLoadState("networkidle")`** can take up to 8 s longer after a request that the page aborted.
- **CDP** is translated, and only what the SDK needs is there: parts of Page, Runtime, DOM, Input, Network, Accessibility, Target and Browser. Anything else fails with `wasn't found`. There are no cookie or storage commands, so nothing can be cleared from here; ask the user.
- **Page console messages** come after `egoAutomated.disable`, as in ego, but objects in them only as their kind.
- **Media**: there is no `MediaRecorder`.
- **PDFs** open without Chromium's viewer and its buttons; download the file instead.
- **Permission prompts and sign-in windows** always go to the user: control passes to them, and comes back once they have answered.

