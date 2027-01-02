# Page pictures for agents

**In short:** a connected agent can ask for a picture of a live FireController page and look at it. It is mainly for working on FireController's own pages, so it is off until an operator turns it on, and it needs a small separate browser service.

An agent calls the `page_picture` tool with a kind of page, an ID when the page shows one item, and `desktop` or `phone`. It gets the picture, the page's visible words, whether the page finished loading and any requests the page made that failed. The failed-request list is limited to ten distinct entries and is not exhaustive; returned page text is capped at 64 KiB (UTF-8 bytes), so later words may be omitted. Neither limit has a separate truncation indicator.

To take a picture from a computer instead, with its own view-only key, use the [picture command](../tools/pageshot/README.md). Its `--scroll-to` option takes a pixel offset or words from a section. The connected agent tool still selects a whole page by kind and ID on this branch.

## What an agent can see

- Only the project its connection selects, and only what its own key can already read. The page is opened as that key and that worker, so every request the page makes is checked as if the agent had made it.
- Only FireController's own pages. The agent names a kind of page and FireController builds the address; an address is never accepted.
- Only looking. The sign-in made for a picture can't change anything, covers one project, ends within two minutes, can't be extended and stops working at once if the key loses its access. Controls that a view-only visitor doesn't get are missing from the picture.

Pictures are returned to the agent and are not stored.

## Taking turns

One picture is taken at a time, in the order they were asked for. Up to eight more wait, at most three of them from one key. A request that would wait more than 20 seconds, or finds the line full, is told to try again. Each picture has 30 seconds. A page that hangs fails without returning a picture. Every successful picture gets a clean browser session. If browser startup or shutdown is still pending after a failure or idle close, further requests can fail with `page_picture_failed` until that browser has been fully cleaned up. The private browser service returns `capture_failed`, which FireController reports to the agent as `page_picture_failed`. The service will not start a replacement browser while the old one is still owned. If cleanup never completes, the isolated service exits so its container supervisor can restart it; without a supervisor, an operator must restart it after ensuring its old browser processes have stopped.

The browser starts for the first request, works through the line and closes shortly after it empties. Between pictures only the small service around it stays running.

## Turning it on

1. Build the service image from the repository root: `docker build -f tools/pageshot/Dockerfile .`
2. Run it where FireController can reach it, with the settings below.
3. Start `fcd` with `--page-pictures-enabled`, `--page-picture-service http://HOST:PORT` and `--page-picture-origin` set to the same address as `FC_PAGE_PICTURE_ORIGIN`.
The setting is startup-only; restart with the flag omitted to disable it.

| Setting | Value |
| --- | --- |
| `FC_PAGE_PICTURE_ORIGIN` | The address FireController's pages are opened on: its own `https` address, or a loopback address such as `http://127.0.0.1`. Pictures of other origins are refused. Browser routing blocks direct foreign requests, but redirects can bypass that routing; use the network isolation below for the service. |
| `FC_PAGE_PICTURE_CONNECT_TO` | Maps the configured page origin to the exact reachable `HOST:PORT` serving FireController inside the private network, without changing the browser origin. Required when the origin address is not directly reachable from the browser network namespace. |
| `FC_PAGE_PICTURE_PORT` | Port to listen on, default 8090. |
| `FC_PAGE_PICTURE_IDLE_MS` | How long the browser stays up after the last picture, default 15000. |
| `FC_PAGE_PICTURE_LIMIT_MS` | Time for one picture, default and maximum useful value 30000. |

A loopback page origin without this mapping reaches the browser service's own network namespace. If the renderer and FireController have separate network namespaces, even on the same machine, use `FC_PAGE_PICTURE_CONNECT_TO` to map that loopback origin to the permitted, reachable FireController endpoint. A numeric address avoids DNS; the mapping is not a reason to relax the network isolation below.

While the startup option is off, hosted connections don't list the tool, any call is told that page pictures are off, and the browser never starts. The local `fcmcp` adapter always lists the tool because its tool list never contacts the service. Enabling without a valid service and origin is refused at startup.

### On Kubernetes

[page-pictures.kubernetes.yaml](../examples/page-pictures.kubernetes.yaml) holds the container, its service and its network rule, for the [managed deployment](hosting.md). Load the image on the server and put its digest in the file.

This example requires the browser and controller to stay on the same node. Removing the default route intentionally prevents replies to remote-node pod addresses. Before applying the example, pin the authoritative controller Deployment to its persistent node using the node's `kubernetes.io/hostname` label and replace `REPLACE_CONTROLLER_NODE_HOSTNAME` in the browser Deployment with that same label value. The controller pods must have `app: firecontroller` in the same namespace, as already required by the network rule. Required pod affinity also prevents scheduling the browser without a matching controller pod on that node. Do not rely on pod affinity alone: Kubernetes does not evict an already scheduled browser when the controller moves. For a controller relocation, disable page pictures first and requalify both placements before enabling them again. Off-node routing is not supported by this isolation setup; do not restore the default route to make it work.

The supported Kubernetes example requires a directly connected IPv4 pod subnet in the browser pod's network namespace. The cluster's network plugin must enforce Kubernetes NetworkPolicy. The page-picture NetworkPolicy is the only network-level control that blocks other pods on that subnet; do not enable this example on a cluster without that enforcement.

Before enabling pictures, independently verify the actual controller pod IPv4 addresses and pinned same-node placement. After the init container completes, verify that the browser pod's routing table retains a directly connected, on-link subnet route covering every serving controller pod address, and that the return path does not depend on a default route. Verify controller-to-browser connectivity and the health checks on that node. Repeat these checks after a controller replacement changes its pod address. Routed point-to-point pod networks, including Calico-style `/32` addressing with replies through the removed default route, and unverified network topologies are unsupported. The init script removes the default route but does not establish or validate this CNI prerequisite; the operator must leave pictures disabled if the prerequisite cannot be established. Do not restore a default route or broaden the permitted network to make an unsupported topology work.

Apply the file in FireController's namespace and verify both ready pods are on the pinned node before enabling the connection, then connect FireController to it with the next deploy: `python3 tools/deploy/deploy.py --page-picture-mode enable`. `disable` disconnects it again, and an ordinary deploy keeps what is there. Enabling the connection also enables pictures at startup.

There the browser opens pages on `http://127.0.0.1`; the example supplies `FC_PAGE_PICTURE_CONNECT_TO` from the numeric FireController Service address and port so Chromium connects to FireController in the cluster instead of the renderer pod's own loopback. That avoids a public address and DNS and permits a pod-selector policy for the FireController path; it does not isolate the browser pod from its own node.

A network rule alone is not enough. The [only-firecontroller.sh](../tools/pageshot/only-firecontroller.sh) init script removes the default IPv4 route, retains the FireController service route, flushes current IPv6 addresses and local routes on the pod interface, and leaves any existing connected pod-subnet route unchanged. The browser has no right to undo that. The IPv6 flush and address-generation setting do not turn off the IPv6 stack or prevent a later Router Advertisement or network-plugin reconfiguration from restoring IPv6 addresses and routes. Before enabling pictures, independently establish and verify that the selected CNI keeps the browser pod's external interface IPv4-only throughout its lifetime, including after reconfiguration. Do not treat an empty address snapshot as that proof or add container privileges or broaden the cluster's sysctl authorization to achieve it; leave pictures disabled if persistent isolation is not established. The enforced NetworkPolicy restricts ordinary pod-to-pod TCP, UDP and SCTP traffic, but traffic to and from the pod's own node is an exception. Neither the policy nor the init script establishes a local-node port allowlist; ICMP behavior also depends on the network implementation. Before enabling pictures, independently establish host-level controls that prevent renderer contact with unrelated node services and unauthorized node clients while retaining required health checks. Otherwise leave pictures disabled. A private route is not proof of host-level isolation.

### Disabling pictures and preparing for any downgrade

Do not start a version that predates page-picture sessions while any of those sessions can still authenticate. Older daemons can interpret a picture cookie for an ordinary credential on the same instance as an ordinary browser sign-in, losing the delegated worker and browser-wide sign-in restrictions even though project writes remain denied.

1. From a clean checkout at `origin/develop`, with a picture-aware release and its deployment helpers qualified for use, run `python3 tools/deploy/deploy.py --page-picture-mode disable`. The helper selects the current develop tip or a qualified forward CI fallback, not an arbitrary older release. Verify that the actual serving deployment is running a picture-aware daemon with issuance disabled, the picture options have been removed, and every process capable of minting a picture session has stopped or been replaced.
2. Keep only picture-aware daemons serving until all previously issued picture cookies have expired. Starting from the verified last possible issuance time, wait at least the two-minute signed lifetime plus the verified maximum clock difference between the issuing and rollback daemons (for a difference bounded by five seconds, wait at least two minutes and five seconds). Use reliable elapsed time and verify the rollback daemon's clock; if clock continuity or complete cessation of issuance cannot be established, do not downgrade. Do not re-enable pictures during this interval. Removing the renderer, closing its browser or deleting its cookies does not revoke copies already issued.
3. The drain is a necessary safety condition, not a supported rollback procedure. The normal managed deployment helper cannot deploy an arbitrarily chosen older checkout: it requires HEAD to match `origin/develop` and does not allow an older CI fallback to replace a newer live release. Keep the picture-aware deployment running with pictures disabled unless a separate downgrade procedure has been qualified, including the compatible daemon, data and deployment-helper generation. See the [hosting recovery requirements](hosting.md). Do not bypass the deployment source checks or re-enable pictures during a downgrade.

## Running the service safely

The service holds no key and stores nothing. Give it its own container with a memory limit of 1 GB, a read-only root filesystem with a small writable `/tmp`, no added privileges, no cluster token, no secrets and no data volume. Allow connections in only from FireController, and out only to FireController. The browser also blocks direct foreign requests and refuses captured foreign content; this is not a substitute for network-level isolation of HTTP redirects.

For the length of one picture it receives a sign-in that can read one project, so treat it as part of FireController: don't share it with anything else, and keep the link between them on a private network.

HTTP is not encrypted, so use it only when both run on the same machine. For a service on another machine, put a TLS proxy in front of it and give its `https` address to `--page-picture-service`, and set the page picture origin to FireController's own `https` address. When the origin has a hostname and no `FC_PAGE_PICTURE_CONNECT_TO` is supplied, the renderer must resolve that hostname within its isolated network namespace. If DNS is unavailable under the required egress restrictions, provision an operator-managed static host mapping for that exact FireController hostname to its permitted endpoint; retain normal hostname and TLS certificate verification. Verify the resolution and connection before enabling pictures, and repeat after endpoint changes. Do not enable general DNS or broaden egress to make resolution work; leave pictures disabled if the exact endpoint cannot be reached within the isolation requirements.
