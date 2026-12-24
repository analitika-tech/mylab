# The end-to-end suite's playbooks

Fixed inputs of the scenario (test/e2e): the suite copies `testdata/` into the
client as `/e2e`, where labctl reads them.

| File | What it is |
| --- | --- |
| `debug.yaml` | a play that prints a fixed message: the permission matrix creates and validates it |
| `check.yaml` | `e2e-check`, e2e's playbook, which the matrix runs as a dry run |
| `sleep.yaml` | `e2e-sleep` and the run that's cancelled: `sleep 300` |
| `site.yaml`, `site-v2.yaml` | a playbook, and its second version |
| `extra.yaml` | prints the extra var `key`: area 22 runs it as `e2e-extra`, with a `key` that holds a template, which the master refuses (RUN-12) |
| `literal.yaml` | `e2e-literal`: prints the extra var `x` and its type, and puts the extra var `cond` in a conditional's template, which Ansible refuses as untrusted, since a run's parameters are data alone (RUN-12) |
| `fail.yaml` | fails on purpose |
| `masked.yaml` | prints `mylab_vars.DB_PASSWORD`, which the output masks |
| `base64.yaml` | `e2e-base64`: prints `mylab_vars.B64_SECRET` in base64, after 0, 1 and 2 bytes, and URL-safe, which the output masks: area 22 runs it (#249) |
| `missing.yaml` | references a variable that no project has |
| `invalid.yaml` | not a playbook: its line 5 maps where a list is wanted |
| `platform.yaml` | a platform playbook that runs on the master, with a platform variable |
| `platform-sleep.yaml` | `nap`, a platform playbook that runs on the master for 300 s: area 13 starts it twice in a project (RUN-09) |
| `pp-echo.yaml` | `pp-echo` and `pp-undeclared`, platform playbooks that run on the master and print `PP_TOKEN`, a platform variable for platform playbooks only, which `pp-echo` names in its platform-only variables and `pp-undeclared` doesn't (RES-10) |
| `pp-host.yaml` | `pp-host`, a platform playbook that runs on the master, names `PP_TOKEN`, and prints `PP_HOST` beside it: every variable of a playbook that names one is the platform's alone, so a project's `PP_HOST` doesn't apply (RES-10) |
| `own-echo.yaml` | `own-echo`, a project's playbook that prints `PP_TOKEN`: refused while the project has none of its own, since the platform's isn't the project's (RES-10) |
| `job.yaml` | `e2e-job` and `e2e-job-pin`, area 44's playbooks of its jobs, which print the extra var `retain_days`: area 44 changes `e2e-job-pin` to `debug.yaml` under a job |
| `job-vars.yaml` | `e2e-job-vars`, which references the variable `E2E_JOB_TARGET`: area 44 deletes it under a job (RUN-10) |
