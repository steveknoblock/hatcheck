# Deep design backlog

Open design changes for the Deep UI (`ui/notebook.html`, `ui/toast.css`).

## To do

- [ ] **Decide whether to keep or remove `POST /notebook/{tag}/posts`.**
  - The notebook view no longer calls it (see Done). It is still registered in `server/routes.go` (`createPostHandler` in `server/notebook_handlers.go`) and listed in `README.md`.

- [ ] **Let the menu bar choose between sidebar menus.**
  - Today the menu bar holds two view icons, Quick note and Notebook (exactly one highlighted, neither ever dimmed), plus the theme toggle. It has no sidebar icon. The notebook list is part of the Notebook view (merged to `develop` 2026-12-06, `feature/menu-bar-views`): it is hidden in Quick note, has a close icon in its own header, and while it is closed in the Notebook view an open icon sits beside the header title. The open/closed choice is remembered in `deep_sidebar_open` and restored when you return to the Notebook view. While no notebook is open, the list stays open whatever the saved choice. See `claude/menu-bar-and-header-design.md`.
  - When a second sidebar menu is added, decide how it is reached (a new menu bar icon that switches the sidebar's content, or something in the header) and make the close icon, the header's open icon and the remembered open/closed state work for any menu rather than only the notebook list. Also decide whether that menu belongs to the Notebook view only, as the notebook list does, or to Quick note too. And decide how its icon's highlight relates to the view icons, since mixing "sidebar showing" and "view showing" in one pressed state was the original problem. The rule so far is that a highlight shows the view on screen and never whether a panel is open.
  
- [ ] **Add infinite scroll to the notebook's post stream.**
  - Today the stream panel loads one page of posts (50 by default, at most 200) and shows a "Load older posts" button (`loadMorePosts()`, `#stream-more` in `ui/notebook.html`). Replace the button with automatic loading: when the bottom of the list scrolls into view, fetch the next page.
  - No server change should be needed. `GET /notebook/{tag}` already pages with `limit` and the `before` cursor (`next_before` from the previous page). See the paging item under Done.
  - To decide: whether to keep a visible end-of-stream line or a fallback button; a loading indicator while a page is in flight; making sure one page is never requested twice at once; and making sure a late page cannot land in a different notebook if the user switches tags (`openTag()` already has a generation guard for the first page).

- [ ] **Insert YAML metadata into the editor document automatically, at least once per save.** (added 2026-11-27)
  - Idea from Steve, still being thought over. When a notebook document is saved, make sure it carries a YAML front matter block (like the imported Apple Notes posts), with fields such as `created`, `modified`, the notebook tag and perhaps a version count.
  - To decide: which fields; whether `modified` updates on every save while `created` is written once; what happens when the document already starts with a `---` block (update it, never add a second one); whether the server writes it in the save handler (`PUT /notebook/{tag}/document`, so every client gets it and the stored data stays consistent) or the browser adds it just before saving; and whether the block is shown collapsed in the editor, reusing `splitFrontMatter()` / the collapsible arrow from the stream (see Done).
  - Related: posts merged into the document bring their own front matter along, so a document can end up with several `---` blocks in the middle of the text. Decide whether Merge should strip or keep them (the stream hides them only for display; Merge inserts the full original post).

- [ ] **Define what the Merged flag means, show unsaved merges, and allow unmerge.** (added 2026-12-01)
  - Decided: the flag is a reminder that a post's text was (possibly) moved into the document. It is not a claim about what the document contains. The editor stays free text and nothing reads or checks it, so deleting or rewriting merged text, before or after a save, does not change the flag. This matches STR-12 and MRG-7/MRG-8 in `claude/deep-business-rules.md`.
  - Gaps found while merging imported notes:
    - Between clicking Merge and saving, the post card shows nothing. The hash is already in `mergedThisSession`, and only the editor status says "Merged — not yet saved."
    - There is no undo. Before saving, the set has no remove operation. After saving, the `deep:merged-from` relation is permanent, so the badge cannot be cleared.
  - Proposed, UI only: show an unsaved mark on the card (for example "Merged (unsaved)", worded to match the final label) as soon as Merge is clicked. Add an Unmerge action on the card that drops the hash from the pending set. It touches only the set, never the editor text.
  - Proposed, stored data (can wait until wanted): after a save, unmerge is a later relation where the latest entry wins, as archive does. This means redefining the badge from "any version in the chain merged it" to "latest entry for this post". Browser undo (Ctrl/Cmd+Z) on the inserted text depends on how Merge inserts it, which has not been checked.
  - Label: the term "Merged" reads as a provenance claim. Alternatives Steve listed (2026-12-01): melded, mixed (mixt), blended, shared, combined, materialized, moved, inserted, placed. Still to choose. Consider whether the button and the badge use the same word, and that the badge records an action, not the current state of the text. Whatever is chosen would also rename the unsaved mark, the Unmerge action, the `X-Merged-Posts` header and the `deep:merged-from` predicate only if the stored name is worth changing (probably not; it can stay as an internal name).
  - To decide: the label (above); whether the mark is per notebook or global like archive (a post tagged `#cooking #apple-notes` can be merged into one document and not the other); whether Unmerge after a save is wanted at all.
  - Set aside: checking at save time that the post text is still in the editor, and deriving the badge from the document text. Both make the editor's contents decide the record, which limits what can be done to the text.
  - Related: front matter and multiple `---` blocks in merged text (see the YAML metadata item).

- [ ] **Make a whole-Deep export include posts and older versions, not only current documents.** (added 2026-11-26, corrected the same day)
  - What an export does today: `/export?namespace=deep/notebook` works with the nested path (tested 2026-11-26; it found the one document saved under the new namespace and exported exactly one object). Hatcheck selects each name's current hash and follows only Collections and Relation objects reachable from it (`traverse` in `internal/share/share.go`). A Deep document is a plain stash, and the relation index (`deep:supersedes`, `deep:merged-from`) is not consulted, so nothing links the document to anything else. An export therefore holds only the current document of each notebook, with no merged posts, no unmerged posts and no earlier versions.
  - Also: notebooks not yet saved since the namespace change still sit under the legacy `notebook/` namespace, so a `deep/notebook` export misses them until they are saved (see lazy migration in the namespace change).
  - Scope: this is about producing an export only. Notebooks stay as they are (a `deep/notebook/<tag>` name pointing at the current document, posts as tagged stashes, the stream from the tag index). Notebooks are not to be stored as collections: a collection is an immutable object, so one holding a notebook's posts would get a new hash on every new post and the name would need repointing each time, and it would change how Deep reads and writes everything.
  - Options: (1) at export time, Deep builds a throwaway Collection for the notebook (its document, version chain and posts), gives it a name such as `deep/export/<tag>`, and exports that name. Hatcheck already follows collections, so no Hatcheck change is needed, but each export leaves a name behind because Hatcheck's export takes a name or namespace. (2) Deep assembles the export itself from the tag index and relations through the Hatcheck API, with no leftover names, but writes its own bundle format. (3) Change Hatcheck's `traverse` to also follow relations found in the relation index (`from:<hash>`), a core Hatcheck change. (4) Write a marker relation per post (for example `deep:post`), which only helps if something reads it.
  - Leaning: option 1 or 2, chosen when an export is actually wanted.
  - To decide: whether to migrate all notebooks into `deep/notebook` first (a one-off re-save script that needs write capabilities); whether the ~38,400 imported posts and archived posts are included; whether older document versions are included; whether leftover `deep/export/…` names are acceptable; and whether Deep's posts need to be identifiable if another app ever writes tagged posts into the same Hatcheck store.
  - Not urgent. Only needed once exporting, publishing or sharing the whole of Deep is on the table.
  - Depends on the `deep/notebook` namespace and `deep:` predicate changes (both merged to `develop` on 2026-11-26).

## Considered and set aside

- [-] **Recent notes list in the Quick note view.** (considered 2026-12-01, set aside the same day)
  - The idea: a short "recently written" list in the Quick note view's right pane, so that after saving you can see the note landed without leaving the view. Framed as an affordance (like the panel divider handle), not a feature.
  - Design that was worked out: a browser-only list in localStorage of `{hash, preview, ts}`, capped at 10 or 20. The preview is the first ~100 characters of the body after `splitFrontMatter()`, whitespace flattened, shown on one line with CSS ellipsis so it follows the pane width. Time cue as minutes, then hours, then "yesterday". No tag chips. Archived notes dropped from the list. Posts are content-addressed, so a stored preview never goes stale; only archived state can change.
  - Clicking an entry: expand in place, read-only, would come first. "Edit as new" would come later. It is the costly part: a post cannot be edited, so it saves as a new post with a new hash, leaves the original in its streams, has no `deep:merged-from` link to the original, needs a full-text fetch by hash, and needs a one-slot draft stash (for example `deep_quick_draft`) so loading a note does not wipe the current draft.
  - Why set aside: a tagged quick note already appears at the top of its notebook's stream (newest first), and untagged quick notes get `#uncategorized`, so every note lands in some stream. The Notebook menu icon returns to the last notebook and refreshes its stream. The list would add stored state, preview rules, archived handling and expand/edit gestures for a small gain, and it showed the signs of an affordance turning into a feature.
  - Revisit if: you find yourself opening a notebook just to confirm a save. Cheaper first step in that case: after saving, a toast that names the notebook(s) the note went to, with the tag as a link.
  - Related, still open in `claude/menu-bar-and-header-design.md`: Quick note view right pane contents, and save-before-switch between notebooks.

## Done

- [x] **Show the number of posts above the list of posts.** (added 2026-11-25, built 2026-11-29, commit `27088ca` on branch `feature/notebook-header`, merged to `develop` on 2026-12-03)
  - The count moved from the stream footer to a header across the editor and stream panels, next to the title: "1,240 posts", plus " · N archived" while archived posts are hidden (`updateHeaderCount`). The "Showing X of Y" wording is gone.
  - The footer keeps the "Show N archived" / "Hide archived" toggle and the "Load older posts" button, and hides itself when neither is needed. The count updates on archive, unarchive, the archived toggle and paging.
  - Tested in a headless browser with a stub API (1,240, 1, 0 and all-archived posts). Not tested signed in. See `claude/menu-bar-and-header-design.md`.

- [x] **Add a button to switch between light and dark modes.** (added 2026-11-26, built 2026-11-27, commit `3ed0ad8` on branch `feature/theme-toggle`, merged via `feature/dark-mode` into `develop` on 2026-11-28)
  - A round icon button at the bottom of the menu bar (right end of the strip below 750px), built on `.icon-btn` with `.theme-toggle` (`ui/notebook.html`). It shows a moon in light mode and a sun in dark mode, so the icon is the mode you would switch to.
  - `toggleTheme()` flips `data-theme` on `<html>` between `light` and `dark` and saves it to `deep_theme` in localStorage. `updateThemeToggle()` keeps the tooltip and `aria-label` in step ("Switch to dark mode" / "Switch to light mode"). The head script still picks the first theme from `deep_theme` or the OS setting.
  - `rpc-dark` counts as dark: clicking the toggle from it goes to `light`. It is still reached through localStorage; offering it from the toggle is an open item in `deep-color-themes.md`.
  - Tested in a headless browser (toggle flips the theme, saves the choice, no console errors). Not tested signed in.

- [x] **Collapse YAML front matter in stream posts behind an arrow.** (2026-11-26, branch `feature/collapsible-front-matter`, confirmed working by Steve)
  - Posts that begin with a closed `---` … `---` block (such as the imported Apple Notes metadata) show a collapsed "Front matter" arrow in the stream; clicking it expands the metadata in a monospaced box. The rest of the post renders as before.
  - Implemented in `ui/notebook.html` with `splitFrontMatter()` and `postContentHtml()` (called from `postHtml()`), using a native `<details>` element.
  - Display only: Merge still inserts the full original post, front matter included. The editor document is unchanged.

- [x] **Page the notebook stream so large tags open quickly.** (2026-11-16, commit `c2fbebe` on branch `feature/notebook-paging`, now on `develop`)
  - `GET /notebook/{tag}` used to fetch every post in a tag, two Hatcheck calls each and one after another, so a tag with thousands of posts took minutes to open. It now returns one page, newest first (default 50, at most 200), with `total`, `has_more` and a `next_before` cursor. `?limit=` and `?before=` select a page.
  - Hatcheck returns a tag's hashes in stored order, so Deep pages from the newest end and never fetches the posts it skips. Posts on a page are fetched 8 at a time.
  - The notebook page has a "Load older posts" button that appends a page without touching the document text.
  - Added `server/notebook_paging_test.go`. The infinite scroll item under To do builds on this.

- [x] **Add a Quick note item to the menu bar.** (2026-11-06, commit `aaf02b1` on branch `feature/menu-quick-note`, merged to `develop` the same day)
  - New document-icon button below the notebooks icon. It calls `showHome()`, so it returns to the home view (quick-compose editor) from any open notebook.
  - It shows the pressed state (`aria-pressed`) while the home view is showing; `showHome()` sets it and `openTag()` clears it.
  - Replaces the way back that was lost when "All notebooks" was removed. Updated the Navigation line in `docs/deep-two-panel-design-summary.md`.

- [x] **Remove the "All notebooks" button from the UI.** (2026-11-06, commit `ea3308f` on branch `feature/remove-all-notebooks`, merged to `develop` the same day)
  - Removed the button, and with it the now-empty tag bar (`.tag-bar` markup, CSS, and its show/hide line on login). Removed the `home-btn` lines in the login handler, `showHome()` and `openTag()`. `showHome()` itself stays, since it still runs after login.
  - This left no button back to the home view (quick-compose editor) from an open notebook; the Quick note menu item above restores it.
  - Updated the Navigation line in `docs/deep-two-panel-design-summary.md`.

- [x] **Remove the "Open" tag input from the tag bar.** (2026-11-06, commit `ded54ef`, developed on `feature/remove-open-input`, merged into `feature/menu-bar-sidebar` and then `develop` the same day)
  - Removed the tag text field and its Open button (`.tag-input-wrap`, `.tag-input`), the `openTagFromInput()` handler, and the two lines in `openTag()` and `showHome()` that kept the field in sync. The tag bar now holds only the "All notebooks" button.
  - Notebooks are now opened from the sidebar list. A new notebook is created by posting text with a new `#tag` from the home view's quick-compose editor.
  - No docs changed; `docs/deep-two-panel-design-summary.md` did not mention the input.

- [x] **Add a narrow menu bar that opens and closes the sidebar.** (2026-11-05, commit `1fad87c` on branch `feature/menu-bar-sidebar`, merged to `develop` on 2026-11-06)
  - Layout, left to right: 48px menu bar, sidebar (notebook list), editor panel, stream of posts. Dividers between panels are draggable.
  - The notebooks icon in the menu bar opens the sidebar. A close icon in the sidebar header closes it, and a closed sidebar takes no space. The sidebar starts closed, and the open or closed choice is remembered (`deep_sidebar_open` in localStorage).
  - Removed the "Notebooks" toggle button from the tag bar. Below 750px the menu bar becomes a horizontal strip above the stacked panels.
  - The menu bar sits below the header and tag bar rather than running the full height of the window.
  - Updated `docs/deep-two-panel-design-summary.md`.

- [x] **Remove the "New post…" box from the notebook view.** (2026-11-03, commit `a3c0f85` on `develop`)
  - Removed the `.composer` block from the right-hand stream panel, its CSS (`.composer`, `.composer-textarea`, `.composer-footer`, `.composer-hint`), the `postToStream()` handler, and the `composer-hint` reset in `openTag()`. The stream panel now shows only the post list.
  - Updated the right-panel line in `docs/deep-two-panel-design-summary.md`.
  - The home view's quick-compose editor (`POST /posts`) is now the only way to write posts from the UI.
  - Server endpoint left in place; see To do.

- [x] **Round the corners of panels and text areas.** (2026-11-03, commit `b382486` on `develop`)
  - Added `--radius: 6px` to the `:root` block in `ui/notebook.html` and applied it to `.doc-textarea` (notebook document and quick-compose), `.composer-textarea` (since removed), `.tag-input` (since removed) and `.post` (post cards, including the dashed failed state).
  - Not rounded: buttons (`.btn`, `.btn-logout`, `.post-merge`, `.back-link`), the toast, and the tag list items. Add `border-radius: var(--radius)` to them if a consistent look is wanted.

- [x] **Move the hardcoded colors to CSS variables.** (2026-11-03, commit `63a2850` on `develop`)
  - Added `--on-accent: #ffffff` (used by `.btn-primary`, `.btn-primary:hover:not(:disabled)`, `.post-merge:hover`) and `--danger-soft: #ff8888` (used by `.toast.error .toast-label` in `ui/toast.css`) to the `:root` block in `ui/notebook.html`.
  - No hardcoded colors remain outside `:root`. `deep-css-colors.xlsx` still lists these two as exceptions and has not been updated.
