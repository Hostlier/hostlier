# Products and workflows

[All guides](../../GUIDE.md)

Deployment and application workflows share one [Go workflow/activity SDK and durable execution journal](go-workflows.md). Application workflows run in private pods and resume from checkpoints. Deployment activities retain the existing plan, approval, apply and inspection protocol; their resources outlive each execution.

`hostlier workflow runs`, `status` and `history` show both execution kinds. Deployment operation receipts include `workflowRunId` for the shared history; existing resource inspection and reconciliation commands remain available.

Compose installed packages with typed inputs, secret references and output bindings using [local products](../local-products.md):

```sh
hostlier product plan --file product.yaml
hostlier product deploy --file product.yaml
hostlier workflow list analytics
hostlier workflow inspect analytics database
hostlier workflow reconcile analytics database
```

Reconciliation independently inspects the original package's resources, then requires approval to recover verified results or clear a verified absent attempt. An uncertain result remains blocked; provisioning is never blindly replayed.

Controller state uses embedded SQLite with automatic migration from the original JSON state. [Controller backup and recovery](../controller-recovery.md) covers the protected metadata bundle, configuration, key and installed packages. Application volumes and database contents need separate backups.

See also [database resources](databases.md) and [scheduled database backups](../database-recovery.md).
