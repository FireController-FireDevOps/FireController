# Page pictures for agents

**In short:** a connected agent can ask for a picture of a live FireController page and look at it. It is mainly for working on FireController's own pages, so it is off until an operator turns it on, and it needs a small separate browser service.

An agent calls the `page_picture` tool with a page's address after `/projects/PROJECT/` and `desktop` or `phone`. Any page of its project works, including the part after `?`: `reviews/pulls/12`, `search?q=words`, `settings?section=reviews`. `delivery` is the project's first page. A page added to the site later works without a change here.

A picture shows one screen. `scroll_to` starts it further down, at a position in pixels or at words from the section to show. The answer says how far down it starts (`scrolled_to`), whether the words were found (`section_found`) and whether more continues below (`cut_off`).

The agent gets the picture, the page's visible words, whether the page finished loading and any requests the page made that failed.

To take a picture from a computer instead, with its own view-only key, use the [picture command](https://github.com/FireController-FireDevOps/FireController/blob/a766526f29269718b382aa036dbf8e3723127091/tools/pageshot/README.md).

## What an agent can see

- Only the project its connection selects, and only what its own key can already read. The page is opened as that key and that worker, so every request the page makes is checked as if the agent had made it.
- Only pages of that project on this site. FireController puts the site and the caller's own project in front of the address, and the browser opens nothing else. The connected-apps pages are outside a project, and the server refuses them to a picture sign-in as well.
- Only looking. The sign-in made for a picture can't change anything, covers one project, ends within two minutes, can't be renewed and stops working at once if the key loses its access. Controls that a view-only visitor doesn't get are missing from the picture, and so are the manager-only parts of Settings, such as the login list.

Pictures are returned to the agent and are not stored.

## Taking turns

One picture is taken at a time, in the order they were asked for. Up to eight more wait, at most three of them from one key. A request that would wait more than 25 seconds, or finds the line full, is told to try again. Each picture has 30 seconds; a page that hangs fails by itself and the next one starts. Every picture gets a clean browser session.

The browser starts for the first request, works through the line and closes shortly after it empties. Between pictures only the small service around it stays running.

## Turning it on

1. Build the service image from the repository root: `docker build -f tools/pageshot/Dockerfile .`
2. Run it where FireController can reach it, with the settings below.
3. Start `fcd` with `--page-picture-service http://HOST:PORT` and `--page-picture-origin` set to the same address as `FC_PAGE_PICTURE_ORIGIN`.
4. Turn on [`settings.pages.pictures`](settings.md) for the instance.

| Setting | Value |
| --- | --- |
| `FC_PAGE_PICTURE_ORIGIN` | The address FireController's pages are opened on: its own `https` address, or a loopback address such as `http://127.0.0.1`. The browser opens nothing else. |
| `FC_PAGE_PICTURE_CONNECT_TO` | Optional `HOST:PORT` that serves that address inside a private network. |
| `FC_PAGE_PICTURE_PORT` | Port to listen on, default 8090. |
| `FC_PAGE_PICTURE_IDLE_MS` | How long the browser stays up after the last picture, default 15000. |
| `FC_PAGE_PICTURE_LIMIT_MS` | Time for one picture, default and maximum useful value 30000. |

While the setting is off, hosted connections don't list the tool, any call is told that page pictures are off, and the browser never starts. The local `fcmcp` adapter always lists the tool because its tool list never contacts the service. If the setting is on but no service is set up, a call says so.

### On Kubernetes

[page-pictures.kubernetes.yaml](https://github.com/FireController-FireDevOps/FireController/blob/a766526f29269718b382aa036dbf8e3723127091/examples/page-pictures.kubernetes.yaml) holds the container, its service and its network rule, for the [managed deployment](hosting.md). Load the image on the server and put its digest in the file. Apply the file in FireController's namespace, then connect FireController to it with the next deploy: `python3 tools/deploy/deploy.py --page-picture-mode enable`. `disable` disconnects it again, and an ordinary deploy keeps what is there. The setting stays off until someone turns it on.

There the browser opens pages on `http://127.0.0.1`, which leads straight to FireController inside the cluster. That way the network rule can allow FireController and nothing else, with no public address and no DNS.

A network rule alone is not enough: it covers only IPv4 between containers. So a first step, [only-firecontroller.sh](https://github.com/FireController-FireDevOps/FireController/blob/a766526f29269718b382aa036dbf8e3723127091/tools/pageshot/only-firecontroller.sh), removes every route out of the container network except the one to FireController, and turns IPv6 off before the browser starts, and the browser has no right to undo that. What remains is the other containers' addresses and the server's address on that network. The rule blocks these except for ping and, on the server, ports 30000 to 32767. The server itself can also connect in, which the health checks need.

The image holds the rules for which addresses it opens, so rebuild it whenever `tools/pageshot` changes, and apply it just before the FireController version that uses it.

Going back to a FireController version from before page pictures needs `--page-picture-mode disable` in the same deploy, because the older version refuses the options and does not start.

## Running the service safely

The service holds no key and stores nothing. Give it its own container with a memory limit of 1 GB, a read-only root filesystem with a small writable `/tmp`, no added privileges, no cluster token, no secrets and no data volume. Allow connections in only from FireController, and out only to FireController. The browser itself also refuses every other address.

For the length of one picture it receives a sign-in that can read one project, so treat it as part of FireController: don't share it with anything else, and keep the link between them on a private network.
