# Page pictures for agents

**In short:** a connected agent can ask for a picture of a live FireController page and look at it. It is mainly for working on FireController's own pages, so it is off until an operator turns it on, and it needs a small separate browser service.

An agent calls the `page_picture` tool with a page's address after `/projects/PROJECT/` and `desktop` or `phone`. Any page of its project works, including the part after `?`: `reviews/pulls/12`, `search?q=words`, `settings?section=reviews`. `delivery` is the project's first page. A page added to the site later works without a change here.

A picture shows one screen. `scroll_to` starts it further down, at a position in pixels or at words from the section to show. A text target sits below the header and any pinned desktop tabs. A pixel target keeps the requested offset within the page’s scroll range. The answer says how far down it starts (`scrolled_to`), whether the words were found (`section_found`) and whether more continues below (`cut_off`).

The agent gets the picture, the page's visible words, whether the page finished loading and any requests the page made that failed. At most ten different failed requests are listed, and the words stop at 64 KiB; the answer doesn't say when either was cut short.

To take a picture from a computer instead, with its own view-only key, use the [picture command](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/pageshot/README.md).

## What an agent can see

- Only the project its connection selects, and only what its own key can already read. The page is opened as that key and that worker, so every request the page makes is checked as if the agent had made it.
- Only pages of that project on this site. FireController puts the site and the caller's own project in front of the address, and rejects pictures that leave the configured origin. It also refuses a picture when the website moved on to another page or project, so the address in the answer is always the page in the picture. The connected-apps pages are outside a project, and the server refuses them to a picture sign-in as well.
- Only looking. The sign-in made for a picture can't change anything, covers one project, ends within two minutes, can't be renewed and stops working at once if the key loses its access. Controls that a view-only visitor doesn't get are missing from the picture, and so are the manager-only parts of Settings, such as the login list.

Pictures are returned to the agent and are not stored.

## Taking turns

One picture is taken at a time, in the order they were asked for. Up to eight more wait, at most three of them from one key. A request that would wait more than 25 seconds, or finds the line full, is told to try again. Each picture has 30 seconds; a page that hangs fails without a picture. Every picture gets a clean browser session. A browser that is still closing keeps its place, so the next request can fail with `page_picture_failed` until it has closed. If it never closes, the service exits and its container restarts it.

The browser starts for the first request, works through the line and closes shortly after it empties. Between pictures only the small service around it stays running.

## Turning it on

1. Build the service image from the repository root: `docker build -f tools/pageshot/Dockerfile .`
2. Start `fcd` with `--page-picture-service` set to one of the connections below, and `--page-picture-origin` set to the same address as `FC_PAGE_PICTURE_ORIGIN`.
3. Run the service with the settings below.
4. Turn on [`settings.pages.pictures`](settings.md) for the instance.

| Setting | Value |
| --- | --- |
| `FC_PAGE_PICTURE_ORIGIN` | The address FireController's pages are opened on: its own `https` address, or a loopback address such as `http://127.0.0.1`. Pictures of other origins are refused. Browser routing blocks direct foreign requests, but redirects can bypass that routing; use the network isolation below for the service. |
| `FC_PAGE_PICTURE_SOCKETS` | The folder shared with FireController, for the `socket` connection. |
| `FC_PAGE_PICTURE_CONNECT_TO` | Optional `HOST:PORT` that serves that address inside a private network, instead of the sockets. With a plain `http` origin it must be a loopback address, or the service doesn't start. Without it or the sockets, the service itself must be able to look up and reach the origin address; where it has no DNS, add a fixed host entry for that name and keep certificate checks on. |
| `FC_PAGE_PICTURE_PORT` | Port to listen on, default 8090. Not used with the sockets. |
| `FC_PAGE_PICTURE_IDLE_MS` | How long the browser stays up after the last picture, default 15000. |
| `FC_PAGE_PICTURE_LIMIT_MS` | Time for one picture, default and maximum useful value 30000. |

While the setting is off, hosted connections don't list the tool, any call is told that page pictures are off, and the browser never starts. The local `fcmcp` adapter always lists the tool because its tool list never contacts the service. If the setting is on but no service is set up, or its connection isn't protected, a call says so.

### Connections

For each picture a sign-in travels twice: to the picture service, and back when its browser opens the page. FireController sends it only where it can't be read on the way:

| `--page-picture-service` | Use it when | What protects the sign-in |
| --- | --- | --- |
| `socket` | The service runs on the same machine, in a container or not. This is the usual choice. | Both ways use Unix sockets in `page-pictures`, a private folder that `fcd` makes in its data directory. The operating system connects such a socket only within one machine, and only `fcd`'s own user can open the folder. |
| `http://127.0.0.1:PORT` | The service runs directly on the same machine. | It never leaves the machine. Any loopback address works, and `localhost` when it leads to one. |
| `https://HOST` | The service is on another machine, behind a TLS proxy. | A verified certificate. The page picture origin must be FireController's own `https` address. |

Anything else, such as plain `http` to another host, still lets `fcd` start, but every picture is refused with `page_pictures_unprotected` before a sign-in is made, and the server's log gives the reason. No setting overrides this: a host name or a promise that both are on one machine is not proof.

With `socket`, the service must run as the same user as `fcd`, have only that folder mounted, and get its path in `FC_PAGE_PICTURE_SOCKETS`. A Unix socket's path can't be longer than about 100 characters. After replacing the data directory, for example with a restored one, restart the service so that it opens the new folder.

### On Kubernetes

[page-pictures.kubernetes.yaml](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/examples/page-pictures.kubernetes.yaml) holds the container and its network rule, for the [managed deployment](hosting.md). Load the image on the server and put its digest in the file. Its volume names the folder in the managed data directory, `/var/lib/firecontroller/data/page-pictures`; change it if yours is elsewhere.

Connect FireController with a deploy: `python3 tools/deploy/deploy.py --page-picture-mode enable`. That sets `socket`, and `fcd` makes the folder. Then apply the file in FireController's namespace. Until the folder exists the container waits, so the other order works too. `--page-picture-mode disable` disconnects it again, and an ordinary deploy keeps what is there. The setting stays off until someone turns it on.

The browser container must be on FireController's own node, because the sockets exist nowhere else. The file asks for that. If FireController moves to another node, pictures are refused or fail until the browser container is started there; nothing is sent.

The container needs no network. A first step, [no-network.sh](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/pageshot/no-network.sh), switches off every interface except loopback before the browser starts, and the browser has no right to undo that. It doesn't depend on the cluster's network plugin or its routes. The network rule blocks the same traffic a second time where the plugin enforces such rules.

The browser opens pages on `http://127.0.0.1`, which the service leads through FireController's socket, so no public address and no DNS is involved.

The image holds the rules for which addresses it opens, so rebuild it whenever `tools/pageshot` changes, and apply it with the FireController version that uses it.

The first version connected over plain HTTP inside the cluster. An ordinary deploy moves that connection to `socket` by itself. Apply the new file right after it, since pictures don't work in between, and delete the Service `firecontroller-page-pictures`, which nothing uses any more.

### Rolling back page pictures

Before selecting an older release, turn off `settings.pages.pictures` and disconnect the service with a deploy using `--page-picture-mode disable` while the selected release and its source-pinned helpers still support that option. Verify the serving deployment has no picture connection options, picture calls cannot mint a sign-in, and every earlier process that could mint one has stopped. Do not rely on the renderer being removed or the deployment command succeeding alone.

Keep picture-aware daemons serving until all earlier picture cookies have expired, including those issued by the former HTTP connection. Changing to sockets does not invalidate those cookies. A daemon from before picture-session restrictions can interpret such a cookie for an ordinary credential as a normal browser sign-in, losing the delegated worker and browser-wide restrictions.

From the verified last possible issuance time, wait at least the two-minute signed lifetime plus the verified maximum clock difference between the issuing and rollback daemons. For a difference bounded by five seconds, wait at least two minutes and five seconds. Use reliable elapsed time and verify the rollback daemon's clock. If the stopping time, clock continuity or difference cannot be established, do not downgrade to a daemon that lacks the picture-session restrictions. Do not re-enable pictures during this drain.

Only then select the older release and perform its normal rollback checks and deploy, without `--page-picture-mode`. The selected revision's deployment helper re-runs with the original arguments; a release predating the option rejects it, and releases that understand it may apply different connection settings. Keep pictures disabled throughout the rollback.

## Running the service safely

The service holds no key and stores nothing. Give it its own container with a memory limit of 1 GB, a read-only root filesystem with a small writable `/tmp`, no added privileges, no cluster token, no secrets and no data volume except the socket folder. With the sockets, give it no network at all. Otherwise allow connections in only from FireController, and out only to FireController. The browser also blocks direct foreign requests and refuses captured foreign content; this is not a substitute for network-level isolation of HTTP redirects.

For the length of one picture it receives a sign-in that can read one project, so treat it as part of FireController and don't share it with anything else.
