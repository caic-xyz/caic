# Pending caic release notes

## Upgrading

- GitHub sign-in through an OAuth app also requests `read:org`, to list the organizations in which you can create a repository. GitHub asks each user to approve it at the next sign-in. Existing sign-ins keep working; the new-repository dialog offers to sign in again to list organizations.
- `GET /server-info/version` is gone. Read the version from `GET /api/caic/v2/server/version`, which requires a signed-in account. `GET /server-info/config` still needs no account.
- In the Go, Kotlin, and Swift SDKs, `TaskListEvent.kind` is a `TaskListEventKind` instead of a string. The wire format is unchanged.
- `GET /auth/{provider}/start?return=app` answers 400. caic no longer ends a login by sending the session token to `caic://auth`, an address that any Android app can claim. Only the native caic Android app, removed in v0.10.1, used it; use Go Mode or a browser instead.
- `gitlab.url` in `config.toml` now selects the GitLab instance for everything: login, merge requests, CI, webhooks, and links. Before, it applied only to login, and API calls went to gitlab.com. caic supports one instance: a server that sets it treats gitlab.com repositories as plain Git remotes, and needs `gitlab.pat.token` to be a token of that instance.
- Users signed in with GitLab must sign out, then in again, before caic uses their sign-in for merge requests and CI. caic now records which GitLab instance issued a sign-in and never sends it to another one; existing sign-ins do not tell.

## Features

- Create a GitHub repository from the new-task form: signed in with GitHub, click **Clone or create a repository**, choose **New on GitHub**, enter a name, and choose **Private** (the default) or **Public**. caic creates it in your account, or in the organization that you choose as **Owner**, with a README as the first commit, clones it, and selects it for the new task. The host's own Git credentials clone and push it, over SSH when most of the host's GitHub checkouts use SSH; when they have no access, the GitHub sign-in of the user does. If the clone fails, the dialog keeps the URL for a retry. API v2: `POST /api/caic/v2/server/repos/github` creates the repository and returns its clone URL.
- When GitHub denies the host's Git credentials access to a repository, caic clones, fetches, and pushes with the GitHub sign-in of the user who acts, or of the task's owner for automation. The sign-in is not stored in the checkout. Remotes such as `ssh://git@github.com/owner/repo` are now recognized as GitHub or GitLab. A repository cloned this way is visible to every account of the server, like any other. GitHub can refuse such a push when it changes a GitHub Actions workflow, for which caic does not request the permission. If users sign in through a GitHub App whose tokens expire, automation can use this only until the token of the owner expires, eight hours by default; the owner's next visit renews it.
- **Update now** follows the update until the server restarts, and shows the cause when the installation fails. Before, a failure reached only the server log. The task list event stream reports the same status to administrators in `update` events.
- **←** on the card of a stopped or purged task collapses its section, then opens the next active task, or the new-task prompt without one.
- caic works with GitLab projects in subgroups, such as `group/subgroup/project`, and, with `gitlab.url` set, with a self-hosted GitLab. It is tested against stubs only; please report what fails on a real instance.
- Clicking an inline container image in a task message or rendered Markdown document opens it full screen; external web images open in a new tab.

## Fixes

- A failed clone says why: the repository is empty, it does not exist or the server has no access to it, the server could not reach the Git host, or the server does not trust the host's SSH key. Before, all read "The Git remote refused the request or could not be reached." On Linux and macOS, a clone that needs credentials or an answer about the host's key no longer waits on the server's terminal.
- When GitHub or GitLab limits requests, every action that needs them says so and when to try again, with the API v2 error `FORGE_RATE_LIMITED`. **Fix CI** and a pull request's CI fix no longer start an agent without the CI logs.
- A push that succeeds but does not get its pull request or merge request says why, such as a rate limit, a missing forge token, or the reason that GitHub or GitLab states. Before, only the server log did. API v2: `SyncResp.prError` holds the error.
- When GitHub refuses requests for a secondary rate limit without stating a wait, caic sends no request with that credential for one minute, as GitHub asks. It used to take the refusal for a missing permission and keep sending requests, for which GitHub can ban an integration.
- After a restart, caic follows the pull request and CI of a task with the sign-in of its owner. Before, a server without a forge token of its own used the sign-in of its most recent user, whoever owned the task. A task without an owner is no longer followed on such a server until its next push.
- After a restart, caic links a task to the newest GitHub pull request from its branch. Before, it searched by relevance, so a branch with several pull requests could get an older one, and the search allows only 30 requests per minute.
- Only administrators see **Check for updates** and **Update now** in **Settings** → **Server**; everyone still sees the version. The server refuses `POST /api/caic/v2/server/update` from other accounts with `FORBIDDEN`; before, any signed-in account could update it.
- **Settings** → **Server** says that the server needs a GitHub token to check for updates. Before, **Check for updates** did nothing without one.
- A task whose stop fails shows the cause, stays listed with the active tasks, and offers **Stop** again. Before, it stayed in `stopping` under the stopped tasks without a message.
- **Fix CI** in the task list is disabled while its task starts, so a second click cannot start a second task.
- The filter at the top of the repository, branch, and model menus is no longer cut off at its right edge.
- A Mermaid diagram wider than its column adapts to it: a horizontal chart turns vertical and long labels wrap. Before, the whole diagram shrank, so its text was hard to read on a phone.
- On a phone, the repository, branch, and model menus stay on the screen. Before, a menu with a long name ran past the right edge.
- A task transcript no longer repeats a quota warning when the reported usage dips by a few percent and climbs back.
- The usage badges follow the quota readings of tasks that mount the host's own `~/.codex` or `~/.claude`. Before, caic took such a mount for another account, so the badges changed only every five minutes. A badge also ignores the small dips that the transcript hides.
- A failed login returns to the sign-in page, which states the cause and keeps the page you were opening for the next attempt. Before, the browser showed raw JSON when you declined access at the provider, used an account that is disabled or not allowed, or took longer than ten minutes.
- In the Go Mode app, the sign-in page lists **Sign in with another device** first.
- DeepSeek Harness tasks no longer upload their session log to DeepSeek. By default, `dsh` adds it to each request to the official API, beside the conversation that the model needs. A task whose agent is already running stops the upload when its agent next starts.
- The web interface loads on a host whose system declares another type for scripts or styles, as an administrator can do in `/etc/mime.types`, or a program in the Windows registry. Before, the browser refused them and the page stayed blank.
- With a self-hosted `gitlab.url`, caic no longer sends the GitLab sign-in of a user to gitlab.com.
- API calls made with a GitLab sign-in use the header that GitLab documents for OAuth tokens. Before, they used the one for personal access tokens.
- A merged GitLab merge request shows as merged. Before, its webhook marked it open.
- caic reads the CI jobs of a GitLab commit past the first 20, so a failure among the later ones is no longer missed, and shows how long each took.
- After a restart, caic links a task to the newest GitLab merge request from its branch, even when it is merged or closed, and never to one that a fork opened from a branch of the same name.
- After a restart, a task shows its pull request or merge request as merged or closed when it is. Before, it showed as open until the next event, and passing CI made caic try to merge it again.

## Documentation updates

- In `docs.caic.xyz/caic/github.md`, under "OAuth setup", add `read:org` to the scopes that caic requests, and that it lists the organizations in which the user can create a repository.
- In `docs.caic.xyz/caic/tasks.md`, under "Keyboard navigation", add that **←** on the card of a stopped or purged task collapses its section and moves to the next active task, or to the new-task prompt without one.
- In `docs.caic.xyz/caic/tasks.md`, under "Create a task", add that **Clone or create a repository**, then **New on GitHub**, creates, clones, and selects a repository, in your account or in the organization chosen as **Owner**, which lists those that let you create repositories.
- In `docs.caic.xyz/caic/github.md`, under "OAuth setup", add that users signed in with GitHub can create a repository from the new-task form. The host's own Git credentials clone and push first; where GitHub denies them access, caic uses the sign-in of the user who acts. Every account of the server sees the cloned repository. A push that changes a GitHub Actions workflow can need host credentials with access. With a GitHub App's client ID, the app needs the write permissions that GitHub lists for `POST /user/repos`: **Administration** and **Repository creation**. An organization that restricts third-party applications must approve the OAuth app before a member can create a repository in it.
- In `docs.caic.xyz/caic/gitlab.md`, say that `gitlab.url` selects the one GitLab instance that caic uses for login, merge requests, CI, and webhooks, and that subgroups are supported.
