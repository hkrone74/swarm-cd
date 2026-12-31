# SwarmCD

A declarative GitOps and Continuous Deployment tool for Docker Swarm.

Inspired by [ArgoCD](https://argo-cd.readthedocs.io/en/stable/).

![SwarmCD UI](assets/ui.png)

## Usage

In this example, we use SwarmCD to deploy the stack in the repo
[swarm-cd-example](https://github.com/m-adawi/swarm-cd-example) to a docker swarm cluster.

First we add the repo to the file `repos.yaml`

```yaml
# repos.yaml
swarm-cd-example:
  url: "https://github.com/m-adawi/swarm-cd-example.git"
```

Then we define the stack in `stacks.yaml`

```yaml
# stacks.yaml
nginx:
  repo: swarm-cd-example
  branch: main
  compose_file: nginx/compose.yaml
```

And finally, we deploy SwarmCD to the cluster
using the following docker-compose file:

```yaml
# docker-compose.yaml
version: '3.7'
services:
  swarm-cd:
    image: ghcr.io/m-adawi/swarm-cd:latest
    deploy:
      placement:
        constraints:
          - node.role == manager
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./repos.yaml:/app/repos.yaml:ro
      - ./stacks.yaml:/app/stacks.yaml:ro
```

Run this on a swarm manager node:

```bash
docker stack deploy --compose-file docker-compose.yaml swarm-cd
```

This will start SwarmCD, it will periodically check the stack repo
for new changes, pulling them and updating the stack.

## Change Configuration directory location

By default, SwarmCD looks for configuration files in the current working directory
(`.`, that translates to `/app` in the docker container).  
You can change this location by setting the `CONFIGS_PATH` environment variable.

Using this, you can then specify a single folder in the `volumes` section.

```yaml
# docker-compose.yaml
version: '3.7'
services:
  swarm-cd:
    image: ghcr.io/m-adawi/swarm-cd:latest
    deploy:
      placement:
        constraints:
          - node.role == manager
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./configs:/app/configs:ro
    environment:
      - CONFIGS_PATH=/app/configs
```

> **NOTE**: due to how Docker Swarm works, it is better to use configs instead of bind mounts.
  But if you only have a single manager node, it's OK to use this feature.

> **NOTE**: `CONFIGS_PATH` only relocates the YAML config files; the path set in `repos_path` is always relative to swarm-cd's working directory (`/app`).

## Manage Encrypted Secrets Using SOPS

You can use [sops](https://github.com/getsops/sops) to encrypt secrets in git repos and
have SwarmCD decrypt them before deploying or updating your stacks.

The stack `nginx-ssl` in the
[example repo](https://github.com/m-adawi/swarm-cd-example)
has two secret files under `nginx-ssl/secrets/` directory.
You can configure SwarmCD files to decrypt them by
setting the property`sops_files` in a stack defenition.

```yaml
# stacks.yaml
nginx-ssl:
    repo: swarm-cd-example
    branch: main
    compose_file: nginx-ssl/compose.yaml
    sops_files: 
      - nginx-ssl/secrets/www.example.com.crt
      - nginx-ssl/secrets/www.example.com.key
```

Then you need to set the SOPS environment variables that are required
to decrypt the files.
Depending on the backend you used for sops encryption, the configuration
can be a little different:
- If you used [age](https://github.com/FiloSottile/age)
to encrypt, you have to mount the age key file to SwarmCD
and set the environment variable SOPS `SOPS_AGE_KEY_FILE`
to the path of the key file.
- If you used gpg, you have to mount the file containing your gpg private
key in the container, and set the environment variable
`SOPS_GPG_PRIVATE_KEY_FILE` to the path of the gpg private key file.
It is also possible to directly provide the gpg key in the `SOPS_GPG_PRIVATE_KEY`
environment variable.

See the following docker-compose example.

```yaml
version: '3.7'
services:
  swarm-cd:
    image: ghcr.io/m-adawi/swarm-cd:latest
    deploy:
      placement:
        constraints:
          - node.role == manager
    secrets:
      - source: age
        target: /secrets/age.key # or /secrets/private.gpg
    environment:
      - SOPS_AGE_KEY_FILE=/secrets/age.key
      # or
      - SOPS_GPG_PRIVATE_KEY_FILE=/secrets/private.gpg
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./repos.yaml:/app/repos.yaml:ro
      - ./stacks.yaml:/app/stacks.yaml:ro
secrets:
  age:
    file: age.key
```

This way, SwarmCD will decrypt the files each time before it updates
the stack.

### Automatic SOPS secrets detection

Instead of specifying the paths of every single secrets you need to decrypt,
you can use the `sops_secrets_discovery: true` option:

- in the `config.yaml` file to enable it globally
- in the `stacks.yaml` file for the individual stacks.

Please note that:

- if the global setting is set to `true`, it ignores individual stacks overrides.
- if the stack-level setting is set to `true`, it ignores the `sops_files` setting altogether.

## Connect SwarmCD to a remote docker socket

You can use the `DOCKER_HOST` environment variable to point SwarmCD to a remote docker socket,
be it in the same swarm or a different host.

In the following example `docker-socket-proxy` talks directly to the host socket proxy,
and SwarmCD connects to it:

```yaml
version: '3.7'

services:
  socket_proxy:
    image: tecnativa/docker-socket-proxy:0.2.0
    deploy:
      placement:
        constraints: 
          - node.role == manager
    volumes: 
      - /var/run/docker.sock:/var/run/docker.sock:ro
    environment:
      TZ: Europe/Rome
      INFO: 1
      SERVICES: 1
      NETWORKS: 1
      SECRETS: 1
      CONFIGS: 1
      POST: 1

  swarm-cd:
    image: ghcr.io/m-adawi/swarm-cd:latest
    environment:
      DOCKER_HOST: tcp://socket_proxy:2375
    configs:
      - source: stacks
        target: /app/stacks.yaml
        mode: 0400
      - source: repos
        target: /app/repos.yaml
        mode: 0400

configs:
  stacks:
    file: ./stacks.yaml
  repos:
    file: ./repos.yaml
```

## Give SwarmCD access to private registries

You can pass the authentication to private container registries via the `~/.docker/config.json` file.

First, encode your credentials with base64 (here we use `printf` to avoid the trailing newline):

```shell
printf 'username:password' | base64
```

Then create the docker config file like this:

```json
// docker-config.json
{
    "auths": {
        "my.registry.example": {
            "auth": "(base64 output here)"
        }
    }
}
```

Lastly, add the config file as secret and mount it to `/root/.docker/config.json`:

```yaml
# docker-compose.yaml
version: '3.7'
services:
  swarm-cd:
    image: ghcr.io/m-adawi/swarm-cd:latest
    deploy:
      placement:
        constraints:
          - node.role == manager
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./repos.yaml:/app/repos.yaml:ro
      - ./stacks.yaml:/app/stacks.yaml:ro
    secrets:
      - source: docker-config
        target: /root/.docker/config.json
secrets:
  docker-config:
    file: docker-config.json
```
Note: if running swarmcd as a user other than root, modify the docker config mount path to match.

## Deploy from a tag with values from another repo

A stack can follow a tag instead of a branch, and take its values from a
second repo, for example an instance repo per site, while the compose file
comes from a product repo. Decision and reasons:
[docs/adr/0001](docs/adr/0001-instanzwerte-aus-dem-instanz-repo.md).

```yaml
# repos.yaml
produkt:
  url: "https://git.example/platform.git"
instanz:
  url: "https://git.example/site-instance.git"
# stacks.yaml
eingang:
  repo: produkt
  tag: v0.3.0            # instead of branch; set exactly one of both
  compose_file: stacks/eingang.yml
  values_repo: instanz   # without: values_file is read from repo, as before
  values_branch: main    # default main
  values_file: cluster/basis/values.yaml
```

- **Tags** are fetched with force every round. Annotated tags are resolved to
  their commit, and a moved tag is followed. A commit on a branch does not
  deploy a stack that follows a tag.
- **Values repos** are fetched once per round before the stacks are updated,
  and the values files are read from the branch head without touching the
  checkout. Stacks sharing a values repo run in parallel up to `concurrency`.
  The revision of such a stack is `<stack commit>+<values commit>`, in the UI,
  in `swarmcd_stack_deployed_info` and in the `state_file`. With
  `deploy_only_on_change`, a commit in the values repo deploys only the
  stacks whose rendered result changes.
- **Configs** with a `file:` are rendered with the values only when marked,
  because many config files carry `{{ }}` of their own. The mark is removed
  before deploying. Rendering happens before `auto_rotate`, so a changed
  value gives the config a new name and the service new tasks.

  ```yaml
  configs:
    gruss:
      file: ./gruss.txt
      x-values: true                    # rendered with {{ .Values.… }}
    alertmanager:
      file: ./alertmanager.yml
      x-values:
        delims: ["[[", "]]"]            # [[ .Values.… ]]; its own {{ }} stay
  ```
- **External secrets** take their name from the values:
  `name: "{{ .Values.secrets.token }}"`. To renew a secret, create it under a
  new name and change the name in the values.
- **A missing value is an error**, as is a values file that cannot be read or
  parsed: the stack keeps running as last deployed and `swarmcd_stack_failing`
  goes to 1. (Upstream renders a missing key as `<no value>`.)
- With `values_file`, the **whole compose file is a template, comments
  included**. Write a literal `{{` in a comment, or a Swarm placeholder such as
  `{{.Node.Hostname}}`, as `{{"{{"}}`.

`stacks.yaml` is read at start only: a new tag there needs a restart of
SwarmCD, unless the stacks come from a repo (next section).

## Read the stacks from a repo

With `stacks_from` in `config.yaml`, SwarmCD reads the stacks from a file in
one of its repos at the start of every round, instead of a `stacks.yaml` at
start. A new tag, a new or a changed stack is then a commit, for example in
the instance repo, and needs no restart. Decision and reasons:
[docs/adr/0001](docs/adr/0001-instanzwerte-aus-dem-instanz-repo.md).

```yaml
# config.yaml
stacks_from:
  repo: instanz          # a repo from repos.yaml
  branch: main           # default main
  file: cluster/basis/stacks.yaml
```

The file has the format of `stacks.yaml`.

- **Either `stacks_from` or `stacks`.** A mounted `stacks.yaml` or `stacks:`
  in `config.yaml` beside `stacks_from` stops SwarmCD at start.
- **Every round** SwarmCD fetches the repo, reads the file from the head of
  the branch (without touching the checkout) and compares it with the stacks
  it manages: a new entry adds a stack, a changed entry (`tag`,
  `compose_file`, `values_file`, …) applies from this round.
- **A removed entry** is no longer managed: the stack keeps running in the
  swarm, SwarmCD stops checking it, drops it from the UI and its metrics, and
  logs `… stack removed from the stacks file`. Remove the stack from the swarm
  by hand (`docker stack rm`).
- **A broken file** (no YAML, not readable, missing) leaves the last valid set
  of stacks in force. **An invalid entry** (unknown `repo` or `values_repo`,
  `branch` and `tag` together, a value of the wrong type) is checked on its
  own: the other entries apply, and the stack it names keeps its last valid
  entry, if it had one. Both are logged every round and set
  `swarmcd_stacks_file_failing` to 1 until the file is fixed.
- **`config.yaml` and `repos.yaml` stay fixed**, as they carry the settings
  and credentials. A stack in the file may only name repos from
  `repos.yaml`; a new repo still needs a restart of SwarmCD.
- If the repo with the file is also a values repo, it is fetched once per
  round for both.
- With `deploy_only_on_change` and a `state_file`, a restart deploys nothing:
  the stacks come back with the first round and are compared with the state.

## How the deployed compose file is written

SwarmCD reads the compose file, renames rotated configs and secrets and
writes it again for `docker stack deploy`. A string stays a string: if
Docker would read a string back as something else, as a value or as a key,
it is written in double quotes. Examples are `"-"` (else a nested list, as in
`wget -O -`), `"null"`, `"~"`, `"1e3"`, `".inf"`, `"? a"`, `"<<"` and control
characters. Whether a string needs it is tried with Docker's own compose
parser, not taken from a list. All other strings are written as before, so a
stack without such strings keeps its deploy hash.

## Prometheus metrics

SwarmCD serves metrics on `/metrics` of the web server (`address`), per stack:

| Metric | Meaning |
|---|---|
| `swarmcd_stack_last_check_timestamp_seconds` | last update check, successful or not |
| `swarmcd_stack_last_success_timestamp_seconds` | last update check without error |
| `swarmcd_stack_last_failure_timestamp_seconds` | last update check with an error |
| `swarmcd_stack_failing` | 1 if the last update check failed |
| `swarmcd_stack_last_deploy_timestamp_seconds` | last successful `docker stack deploy` |
| `swarmcd_stack_deployed_info{revision}` | commit of the last successful deploy |
| `swarmcd_stack_deploys_total`, `swarmcd_stack_failures_total` | counters |

With `stacks_from`, also `swarmcd_stacks_file_failing` (1 if the stacks file
could not be read or has an invalid entry), `swarmcd_stacks_file_info{revision}`
(commit of the file read last) and
`swarmcd_stacks_file_last_success_timestamp_seconds`.

A stale `last_check` means the update loop is stuck; `failing` means a stack
cannot be pulled, rendered or deployed. With `deploy_only_on_change` and a
`state_file`, the last deploy survives restarts.

## Documentation

See [docs](https://github.com/m-adawi/swarm-cd/blob/main/docs).
