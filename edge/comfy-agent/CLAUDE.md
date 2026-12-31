# comfy-agent

A chat, in the terminal or as a web page, that lets a local language model
draft ComfyUI workflows.
Go, standard library only, one executable, no files read or written locally.
Optionally it can also file a request for a model file; it never downloads one.

## Why it is built this way

An "agent" is a model in a loop where some replies are treated as actions.
The model never executes anything; this program does. So the list of tools
in `tools.go` is the whole security boundary, and the rule for changing it
is: start with the least access, add an ability only when the need is real
and the risk is understood.

What the model can cause, in full:

| Tool | Effect | ComfyUI call |
|---|---|---|
| `search_nodes`, `node_info` | read the node catalog (loaded once at start) | `GET /object_info` |
| `list_workflows` | list saved workflow paths | `GET /userdata?dir=workflows` |
| `read_workflow` | read one file under `workflows/` | `GET /userdata/workflows%2F…` |
| `search_templates` | search the example workflows ComfyUI ships | `GET /templates/index.json` |
| `read_template` | summary of one, with which model files are installed | `GET /templates/<name>.json`, `GET /models/<folder>` |
| `get_memory` | read its notes file | `GET /userdata/agent%2Fmemory.md` |
| `save_memory` | replace that file, keeping one previous version | `POST` of the same and of `agent%2Fmemory.previous.md` |
| `save_workflow` | write `workflows/agent/<name>.json` after validation | `POST /userdata/workflows%2Fagent%2F…` |

Deliberately absent: queueing a run (`POST /prompt`), deleting, uploading,
installing nodes, downloading, any shell or local file access, and any web
access beyond the optional lookup below.

### Optional: model requests (`-publishers`)

Off unless the launcher passes `-publishers a,b,c`. It adds four tools and
one outside address, `https://huggingface.co`:

| Tool | Effect | Call |
|---|---|---|
| `list_repo_files` | names and sizes of the `.safetensors` / `.gguf` files in one repository | `GET huggingface.co/api/models/<repo>/tree/main` |
| `read_model_page` | the repository's description page as text, cut at 7,000 characters | `GET huggingface.co/<repo>/raw/main/README.md` |
| `request_model` | append a record to `agent/model-requests.json` in ComfyUI's user folder | `GET` + `POST /userdata/agent%2Fmodel-requests.json` |
| `list_model_requests` | read that file back | `GET` of the same |

The helper still downloads nothing. A request is a note for a person; what
fetches the file is outside this program (in this homelab, the
`get-new-model` skill: archive first, then copy to the PC).

Rules, all in `models.go` and each with a test:

- The model supplies a repository name and a file path, never an address.
  Both are checked against strict patterns and the address is built here.
- The publisher must be on the `-publishers` list.
- Only `.safetensors` and `.gguf`. The older `.ckpt` / `.pt` / `.pth` /
  `.bin` formats can run code when loaded; they are not even listed.
- The file must exist in the repository's own listing, be under
  `-max-request-gb` (default 80), not already be installed under that name,
  and not already be waiting. At most 20 requests wait at once.
- The folder must be one ComfyUI reports as a model folder (`custom_nodes`
  and `configs` excluded).
- The description page (since 2026-12-30) is text written by others, so it
  comes labelled as reference and only from the listed publishers. That
  label is guidance to the model, not a barrier: what bounds a misleading
  page is that the tools cannot run, download or delete anything.
- Every web call is a `GET` with fixed headers and no body. That alone does
  not stop data leaving, because an address can carry data; the pattern and
  publisher checks on the repository name are what limit that. Keep it so:
  no tool may take an address from the model.
- Pagination follows a `Link` header only when it stays on the same site.

The record carries the size and SHA-256 from Hugging Face, so whoever
fetches the file can verify it. `reason` and every other field were written
by a model: whoever acts on a request treats them as data and re-checks
the repository and file independently.

The same file is how the model learns the outcome. The person handling a
request sets `status` to `installed` (or `declined`), `installed_as` to the
name ComfyUI lists the file under, and optionally `note`. A file fetched
without a request can be added as a new `installed` record for the same
purpose. The node list is re-read at the start of every user request, so a
newly installed file's name appears in `node_info` without a restart.

The request file can only be reached through ComfyUI, so ComfyUI must be
running to read or update it.

Other guards:

- The HTTP clients ignore proxy settings and refuse redirects, so neither
  server can send the program to a third address. The two base addresses
  come from flags and must be bare `http(s)://host:port`.
- A saved name is limited to letters, digits, space, `_` and `-`, so it
  cannot form a path. Reads reject `..` and anything not ending in `.json`.
- Node types marked `api_node` in the catalog (they send the inputs to an
  outside paid service) are hidden from search and rejected by validation.
- A lookup repeated word for word in one request is answered with a short
  notice instead of being run again, and one request is capped at
  `-max-steps` model calls (default 30).

**This only holds while ComfyUI has no custom nodes and no ComfyUI-Manager.**
A workflow can only chain installed node types, so a custom node that runs
code or fetches URLs widens what a saved workflow can do when the user runs
it. Re-read the tool list against the catalog after installing any.

## Going in circles

The local model tends to repeat a failed search in slightly different words
until the step limit. The case that led to this: it looked for a "SAM3
loader" over 40 times, while SAM3 loads through `CheckpointLoaderSimple` and
an official template shows it. Instructions and "you already asked that"
replies did not stop it, so the program does (`circles.go`):

- The first `search_nodes` of a request also returns matching templates. The
  prompt says to look there first; the model often does not.
- `search_nodes` takes `output_type`, which lists the nodes that produce a
  connection type, real sources before pass-through nodes.
- A search that shows no new line, a repeated call or an error counts as
  unproductive. Three in a row add a hint; six in a row, or 14 in one request,
  end the lookups.
- Then, and at the step limit, the model is asked once more **without tools**
  to answer from what it has. That note is not kept in the history.

`save_workflow` checks types and names, not sense. In one test the model
wired a mask picture where the masked photo belonged; it validated and was
described to the user as correct. Check the wiring of a new kind of workflow.

## Built-in templates

ComfyUI serves its own library of official examples, so the model can work
from current ones instead of its training, with no web access. Entries
that need a paid online service are left out: the index marks them
`openSource: false` (local ones say `true`, or nothing for older entries).
Compared with the nodes actually used, on 2026-12-30 (package 0.11.135, 754
entries): all 280 entries kept use only local nodes, so the flag is
reliable; `read_template` still refuses one that contains an `api_node`. The
library changes with ComfyUI updates.

## Memory

One text file, `agent/memory.md` in ComfyUI's user folder (so it is private
wherever that folder is, and needs ComfyUI running). The model reads all of
it and replaces all of it; the program (`memory.go`) enforces the rest:

- At most 4,000 characters. A longer save changes nothing and returns
  `size exceeded: <n> characters, maximum 4000`.
- It is added to the system prompt when a conversation starts and at `/new`,
  so the model does not have to remember to look.
- A save is refused if the file changed since this session read it (two
  sessions can be open); the refusal carries the current text.
- The version before the last save is kept in `agent/memory.previous.md`.
- Every save prints the lines added and removed; `/memory` prints the file.

Memory makes a mistake or a misleading web page last beyond one chat. The
prompt says to store only what the user stated or confirmed, but that is not
enforceable, which is why each change is shown.

## Workflow format

Two formats are involved. The model writes ComfyUI's **API format**
(`{"1": {"class_type": …, "inputs": {…}}}`), because it names every input
and so can be checked against `/object_info`. `save_workflow` then converts
the checked graph to the **editor format** (`editor.go`), because that is the
only one ComfyUI's workflow sidebar opens: an API-format file there fails
with "e is not iterable" (seen 2026-12-30; files saved before then are API
format and open only with Ctrl+O).

- **Values are written by name** (`widgets_values_named`), never as the
  positional `widgets_values` list. The order of that list depends on
  front-end rules the catalog does not show (predicting it matched only 2268
  of 2560 nodes in 168 real workflows, and a miss is a silent wrong value).
  The front end (1.61.21) restores by name while its setting
  `Comfy.Workflow.NamedValuesRestore` is on. That is the default, but it is
  marked experimental: if saved files ever open with every value at its
  default, look there first.
- **Seeds are saved as `control_after_generate: fixed`.** Left out, the editor
  would randomize them.
- Optional inputs the model left out appear with the editor's defaults.
- An any-type input (`*`, `COMFY_MATCHTYPE_V3`) must be a connection. The
  editor has no field for it and would drop a plain value, so the validator
  rejects one and points to the primitive nodes.
- Node positions are a simple left-to-right layout by connection depth.

`read_workflow` turns an editor-format file back into API format when nothing
would be lost (no subgraphs, notes, muted or bypassed nodes, all values by
name), so the model can edit its own files, including after the user changed
them. Any other file is summarized.

Checked 2026-12-30 in the real editor (headless Chrome, writes blocked):
15 of the user's workflows, exported to API format, converted and reloaded,
gave back every value except plain values on any-type inputs in 2 of them
(now rejected); plus a graph with nested dynamic choices and a 12-item
growing list. Repeat that comparison after a ComfyUI front-end upgrade.

Newer node inputs: a `COMFY_DYNAMICCOMBO_V3` input takes one of its option
keys, and that option's own inputs are written `"<input>.<name>"`. A
`COMFY_AUTOGROW_V3` input is written as `"<input>.<slot name>"` entries.
The validator checks these when present but does not demand the
sub-inputs, because ComfyUI fills their defaults.

## Validation

`ValidateGraph` (graph.go) checks: known local node types, required inputs
present, no unknown inputs, numbers in range, choices copied exactly from
the catalog (this is what catches a wrong model file name), connections
that point at an existing node and output with a matching type, at least
one output node, no loops. Its messages are written for the model to act
on. It was compared with ComfyUI's own validator on a 31-node LTX graph the
model produced: ComfyUI found nothing further. (To ask ComfyUI's validator
without running anything, post the graph to `/prompt` with a required
literal input removed from every output node: the reply lists every error
in the graph and nothing is queued.)

Passing validation means ComfyUI will accept the graph. It does not mean
the result looks good.

## Reading saved workflows

The user's own editor-format files are 40-130 KB, far more than the model's
context, so for those `read_workflow` returns a summary: per node its type, widget values and
incoming connections, subgraph contents included. A node type missing from
the catalog is marked `NOT AVAILABLE HERE`; without that mark the model
searched in circles for a custom node an example file used.

## Context

History is kept under about 60,000 characters by emptying the oldest tool
results (JSON runs near 3 characters per token; the server here has a
32,768-token context). Each tool result is capped at 8,000 characters
(16,000 for a workflow or template that is being read).
Saved chats and the memory file are the only things stored between runs.

## Chat page (`-listen`)

`-listen 127.0.0.1:8189` serves the same chat as a web page (`web.go`,
`web/`, compiled in) instead of using the terminal. It gives the model no
new ability.

- One conversation, shared by every browser that opens it. The work runs in
  the program, so a phone that goes to sleep misses nothing. A terminal chat
  is a separate process with its own conversation; both use the one memory
  file.
- **There is no login.** Who can reach the port is for the network to decide,
  so bind it to localhost and put something with an access policy in front.
- Requests are accepted only for the host names in `-hosts` (plus
  localhost), and posts only from the page's own origin as JSON. Without that,
  any web site open in a browser on an allowed machine could use the page.
  A new name or address for the page has to be added to `-hosts`.
- **Several copies can run side by side**, each with its own `-comfy` and
  `-listen` port. Chats, memory and requests live in that ComfyUI's user
  folder, so the pairing decides where they are written. `-name` puts a label
  in the page header, and the page's ComfyUI link follows `-comfy` (`/about`).
- The model's text is placed as text, never as HTML, and the page's policy
  allows no outside content. The page stores nothing in the browser.

## Saved chats

The model server keeps no conversations (llama-server has no such store; its
own chat page keeps them in the browser), and every request carries the
whole history. So this program saves them (`chats.go`): one file per chat,
`agent/chats/<id>.json` in ComfyUI's user folder, after every answer, from the
page and the terminal alike (not `-ask`). The page's **Chats** button lists,
opens and deletes them.

- Opening a chat continues it, with the current instructions and memory in
  front; the instructions are not stored.
- If another session wrote to the same chat meanwhile, the save goes to a new
  file instead of overwriting it.
- The model has no tool that reaches them, and a test holds that.
- Nothing is removed automatically.

## Build and run

```bash
go test -race ./...
GOOS=windows GOARCH=amd64 go build -trimpath -o comfy-agent.exe .
comfy-agent -model http://<model-host>:<port> [-comfy http://127.0.0.1:8188]
comfy-agent -model … -ask "one request"     # answer once and exit
comfy-agent -model … -listen 127.0.0.1:8189 -hosts mypc -name main   # chat page
comfy-agent -model … -publishers Comfy-Org,Lightricks   # switch model requests on
```

`-model` is any OpenAI-compatible chat endpoint with tool calling
(llama-server). In the chat, `/new` starts over, `/memory` shows the memory file and `/quit` exits.

Everything the user types, and the node catalog, saved workflow summaries
and input file names the tools return, is sent to the model server.
