# Install labctl

labctl is the command line of mylab. This master serves it for every
platform, in its own version, %%version%%.

## On Linux

Download it from this instance, and put it on your path:

```sh
curl -fsSL %%public_url%%/api/v1/cli/downloads/linux/amd64 -o labctl
chmod +x labctl && sudo mv labctl /usr/local/bin/
```

## Log in

```console
$ labctl login %%public_url%%
Approve the login in your browser.
```

Then [deploy a stack](../guides/deploy-a-stack.md).
