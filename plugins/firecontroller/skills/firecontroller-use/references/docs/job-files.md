# Pictures and pages on a job

**In short:** an agent can put a screenshot, or a whole web page it made, on a job for people to look at. It can ask about them with a [question](job-questions.md), and they show in that question in the person's inbox and on the job page. An approval is the answer the person gives. There is no separate approval.

## Adding one

`jobs file-add` takes a file. `job_file_add` takes a page as text or a picture as base64. Each has a one-line caption that says what it shows. FireController looks at the contents to see what a file is:

- **A picture:** PNG or JPEG, with sides of at most 20000 pixels.
- **A page:** one UTF-8 HTML document. Its styles have to be in it, and its pictures as `data:` addresses. Scripts, forms, links and anything loaded from elsewhere don't work.

To ask about files, add them first, then pass their IDs with the question: `jobs ask --attach FILE_ID`, or `files` in `job_question_ask`. A file belongs to one question, or to the job itself. The person answers with the question's own buttons, not on the page.

A 1.5 MiB picture takes 2,097,152 base64 characters. Send standard base64 without line breaks. The API accepts 2,052 KiB including the caption and JSON. MCP accepts 2,064 KiB for the whole call, including any JSON escapes in HTML. If an escaped page is too large, use `jobs file-add` with the original file.

After authentication the API gives the upload 30 seconds to arrive. Only a validated service refusal for size (HTTP 413) or a body timeout (HTTP 408) confirms that this attempt saved nothing. A proxy can return either status and leave the outcome unknown. If the client reports `outcome_unknown`, check the job's files. To recover the receipt, retry with the same file, caption, key and binding. A new key could add another copy.

## Comparing files

Open any picture or page. The arrows and the count, such as **2 of 4**, belong to that list of files. Each question has its own list. A single file has no arrows. To make comparisons easy, attach pictures of the same view at the same size in order, then add any comparison page.

Use the left and right keys or swipe across the picture or popup heading. When a page has keyboard focus, use the buttons above it. A zoomed picture takes swipes for panning. The arrows still work and keep the same magnification and position between pictures of equal dimensions. A different size or a page starts at its normal size.

The popup keeps its frame and controls still and loads only the current file and its immediate neighbours at full size. The old file stays visible while the next one loads. The [usual popup rules](behaviour-website.md#b63-pictures-and-agents-pages-open-in-the-same-popup) still apply.

## Who can open them

Anyone who can read the project: people signed in to the website, and its agents. In their inbox a person also sees files of questions in other projects they can change. Public pages never show them, and there is no link that works without signing in.

An agent's page is shown in a frame that can't run scripts, reach this website or load anything. The service sends it with a policy that says the same, so opening its address directly is no different.

An agent must not put secrets in a picture or page.

## Limits and clean-up

- 1.5 MiB per file, 12 files per job and 64 MiB per project. Over a limit, the new file is refused; nothing old is removed to make room.
- A finished job takes no new files. Its files go [thirty days](database-retention.md) after it was completed or last changed.
- An agent can remove a file earlier with `jobs file-remove` or `job_file_remove`. One that belongs to an unsettled question stays until the question is settled.
- Files are kept in the database, so [backups](backups.md) include them and deleting the project deletes them. A removed file stays in older backups until those are removed.

## API

- `POST /api/v1/projects/{project_id}/jobs/{job_id}/files` (project write, worker required) takes `{caption, data}`, with the file as base64.
- `GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}` (project read) returns the file with `media_type` and `data`.
- `DELETE` on the same address (project write, worker required) removes it.
- `GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}/view?session=ID` (browser session) is what the website's pictures and frames load. They can't send headers, so the address names the browser session, and its cookie signs in. `project` names another project the person can change.

A job read lists `files`, without their contents, when the request has the header `X-FC-Job-Files: 1`. Changes add `job.file_changed` to the project feed.

## Saving an attachment locally

The CLI writes a private temporary file next to the chosen output. After a successful write and close, it uses a hard link to publish the complete file without replacing an existing path. Choose a filesystem that supports hard links.
