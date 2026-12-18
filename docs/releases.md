# Releases

## Same-user trust scope

The deployment and rehearsal helpers under `tools/deploy` trust the installation operator account they run as. A process running as that account, or as root, can already replace the image, the helpers and the database, so changing a file or directory entry in place while a helper runs is outside the helpers' protection. The helpers check identities, digests and leases to catch mistakes, interruptions and other accounts, not to defend against that operator. Review findings that only describe a same-user or root process editing, replacing or relinking operation files mid-run are declined with this section as the reason. Findings about other accounts, provider workers, interruptions, crashes and I/O errors stay in scope.
