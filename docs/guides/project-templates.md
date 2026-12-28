# Save a project as a template

If you make the same kind of project often, save one that is set up the way you like it. Everyone in the
workspace can then create its services again, already connected to each other.

## Save one

1. Open the project's settings and press **Save as Template…**. You need to be an admin of the workspace.
2. Give it a name. If the project has several environments, choose the one to save.
3. Look through the values:
   - **Secrets** are never saved. *Generate New* gives each new project one of its own, in the same form
     (passwords of your databases, `JWT_SECRET`). *Ask Each Time* has it entered when the template is
     used (`STRIPE_API_KEY`).
   - **Other values** are saved as they are, or asked for each time.
4. Press **Save**.

Servera takes a value for a secret when the variable is [sealed](variables.md) or named like one, or when
it is a connection string with a password in it. A sealed one is sealed in the new project too. Look through the other values yourself: a secret in a
variable called `NOTE` is not recognised. A secret in a start command or in a request's header is saved
with the settings; put it in a variable first.

## Use one

Press **+**, choose **Template**, and pick yours at the top. On the home page it makes a new project; in
a project it adds the services beside those that are there. If the template asks for values, enter them
first; one left empty can be set later in the service's variables.

Every new project has its own passwords and its own generated domains. Values that named the old
project's domains lead to the new one's.

## From the CLI and for agents

```bash
servera templates save Shop              # shows what becomes of each value, then asks
servera templates save Shop --ask LOG_LEVEL --generate api.SIGNING_KEY -y
servera add -t Shop                      # asks for what the template was saved without
servera add -t Shop -v STRIPE_API_KEY=… -v api.REGION=eu   # in a script
servera templates delete Shop
```

`--keep`, `--generate` and `--ask` take a variable (`LOG_LEVEL`, in every service) or one of a service
(`api.LOG_LEVEL`); the rest is as suggested. `-v NAME=` leaves a value to be set later. If a built-in
template has the same name, `servera templates` shows the ID to add yours with.

Agents have `save-template`, `deploy-template` and `delete-template` in the [MCP server](mcp.md). They
need an API token of yours that is not limited to one project, and deleting waits for your yes in Servera.

## What is in it

| Saved | Left out |
|---|---|
| Services, databases and buckets with their settings | Their data and files |
| Volumes, empty | Backups, and that services [share a volume](volumes.md#sharing-a-volume): share it again in the new project |
| Variables, references and shared variables | Secrets |
| Whether a service had a domain, and sign-in before it | Custom domains and TCP proxies |
| Repository, branch and folder, or image | The server it ran on |

- An app that was uploaded (`servera up`, or a dropped folder) has no source to save: its service is
  created and waits for an upload.
- A shared variable that the project already has keeps its value.
- From a project that was imported from Railway, references to `RAILWAY_*` become `SERVERA_*`. An app that
  reads `RAILWAY_*` itself needs the new names in its code or variables.
- A template is a snapshot. Changing the project later does not change it, and the other way round. To
  change a template, delete it and save the project again.

## Delete one

Settings → People → **Templates**, for admins of the workspace. Projects made from it stay as they are.
