# Page pictures for agents

**In short:** a connected agent can ask for a picture of a live FireController page and look at it. It is mainly for working on FireController's own pages, so it is off until an operator turns it on, and it needs a small separate browser service.

An agent calls the `page_picture` tool with a page's address after `/projects/PROJECT/` and `desktop` or `phone`. Any page of its project works, including the part after `?`: `reviews/pulls/12`, `search?q=words`, `settings?section=reviews`. `delivery` is the project's first page. A page added to the site later works without a change here.

A picture shows one screen. `scroll_to` starts it further down, at a position in pixels or at words from the section to show. The answer says how far down it starts (`scrolled_to`), whether the words were found (`section_found`) and whether more continues below (`cut_off`).

The agent gets the picture, the page's visible words, whether the page finished loading and any requests the page made that failed.

To take a picture from a computer instead, with its own view-only key, use the [picture command](https://github.com/FireController-FireDevOps/FireController/blob/c21764fc7d2fba16c57270274bba8c3fef2f1693/tools/pageshot/README.md).

## What an agent can see

- Only the project its connection selects, and only what its own key can already read. The page is opened as that key and that worker, so every request the page makes is checked as if the agent had made it.
- Only pages of that project on this site. FireController puts the site and the caller's own project in front of the address, and rejects pictures that leave the configured origin. The connected-apps pages are outside a project, and the server refuses them to a picture sign-in as well.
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
| `FC_PAGE_PICTURE_ORIGIN` | The address FireController's pages are opened on: its own `https` address, or a loopback address such as `http://127.0.0.1`. Pictures of other origins are refused. Browser routing blocks direct foreign requests, but redirects can bypass that routing; use the network isolation below for the service. |
| `FC_PAGE_PICTURE_CONNECT_TO` | Optional `HOST:PORT` that serves that address inside a private network. |
| `FC_PAGE_PICTURE_PORT` | Port to listen on, default 8090. |
| `FC_PAGE_PICTURE_IDLE_MS` | How long the browser stays up after the last picture, default 15000. |
| `FC_PAGE_PICTURE_LIMIT_MS` | Time for one picture, default and maximum useful value 30000. |

While the setting is off, hosted connections don't list the tool, any call is told that page pictures are off, and the browser never starts. The local `fcmcp` adapter always lists the tool because its tool list never contacts the service. If the setting is on but no service is set up, a call says so.

### On Kubernetes

[page-pictures.kubernetes.yaml](https://github.com/FireController-FireDevOps/FireController/blob/c21764fc7d2fba16c57270274bba8c3fef2f1693/examples/page-pictures.kubernetes.yaml) holds the container, its service and its network rule, for the [managed deployment](hosting.md). Load the image on the server and put its digest in the file.

This example requires the browser and controller to stay on the same node. Removing the default route intentionally prevents replies to remote-node pod addresses. Before applying the example, pin the authoritative controller Deployment to its persistent node using the node's `kubernetes.io/hostname` label and replace `REPLACE_CONTROLLER_NODE_HOSTNAME` in the browser Deployment with that same label value. The controller pods must have `app: firecontroller` in the same namespace, as already required by the network rule. Required pod affinity also prevents scheduling the browser without a matching controller pod on that node. Do not rely on pod affinity alone: Kubernetes does not evict an already scheduled browser when the controller moves. For a controller relocation, disable page pictures first and requalify both placements before enabling them again. Off-node routing is not supported by this isolation setup; do not restore the default route to make it work.

The supported Kubernetes example requires a directly connected IPv4 pod subnet in the browser pod's network namespace. The cluster's network plugin must enforce Kubernetes NetworkPolicy. The page-picture NetworkPolicy is the only network-level control that blocks other pods on that subnet; do not enable this example on a cluster without that enforcement.

Before enabling pictures, independently verify the actual controller pod IPv4 addresses and pinned same-node placement. After the init container completes, verify that the browser pod's routing table retains a directly connected, on-link subnet route covering every serving controller pod address, and that the return path does not depend on a default route. Verify controller-to-browser connectivity and the health checks on that node. Repeat these checks after a controller replacement changes its pod address. Routed point-to-point pod networks, including Calico-style `/32` addressing with replies through the removed default route, and unverified network topologies are unsupported. The init script removes the default route but does not establish or validate this CNI prerequisite; the operator must leave pictures disabled if the prerequisite cannot be established. Do not restore a default route or broaden the permitted network to make an unsupported topology work.

Apply the file in FireController's namespace and verify both ready pods are on the pinned node before enabling the connection, then connect FireController to it with the next deploy: `python3 tools/deploy/deploy.py --page-picture-mode enable`. `disable` disconnects it again, and an ordinary deploy keeps what is there. The setting stays off until someone turns it on.

There the browser opens pages on `http://127.0.0.1`, which leads straight to FireController inside the cluster. That way the network rule can allow FireController and nothing else, with no public address and no DNS.

A network rule alone is not enough: it covers only IPv4 between containers. So a first step, [only-firecontroller.sh](https://github.com/FireController-FireDevOps/FireController/blob/c21764fc7d2fba16c57270274bba8c3fef2f1693/tools/pageshot/only-firecontroller.sh), removes the default IPv4 route, retains the FireController service route, turns IPv6 off before the browser starts, and leaves any existing connected pod-subnet route unchanged. The browser has no right to undo that. In the supported connected-subnet topology, the remaining network reaches the other containers' addresses and the server's address on that network. The enforced network rule blocks these except for ping and, on the server, ports 30000 to 32767. The server itself can also connect in, which the health checks need.

The image holds the rules for which addresses it opens, so rebuild it whenever `tools/pageshot` changes, and apply it just before the FireController version that uses it.

Going back to a FireController version from before page pictures needs `--page-picture-mode disable` in the same deploy, because the older version refuses the options and does not start.

## Running the service safely

The service holds no key and stores nothing. Give it its own container with a memory limit of 1 GB, a read-only root filesystem with a small writable `/tmp`, no added privileges, no cluster token, no secrets and no data volume. Allow connections in only from FireController, and out only to FireController. The browser also blocks direct foreign requests and refuses captured foreign content; this is not a substitute for network-level isolation of HTTP redirects.

For the length of one picture it receives a sign-in that can read one project, so treat it as part of FireController: don't share it with anything else, and keep the link between them on a private network.

HTTP is not encrypted, so use it only when both run on the same machine. For a service on another machine, put a TLS proxy in front of it and give its `https` address to `--page-picture-service`, and set the page picture origin to FireController's own `https` address without `FC_PAGE_PICTURE_CONNECT_TO`.
