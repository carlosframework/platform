# media-engine: one Fargate task per conversion

This module runs CARLOS media conversion. Each conversion gets its own Fargate
task, which downloads one source, converts it, uploads the results and exits.
The module creates the image repository, a private network, the IAM roles, one
task definition per preset and class, and a reaper that stops any task left
running too long.

A task holds no AWS credentials. It has no task role, and the console hands it
presigned requests for that one conversion.

```hcl
module "media_engine" {
  source                 = "git::https://github.com/carlosframework/platform.git//infra/modules/media-engine?ref=<release-tag>"
  name                   = "carlos-example-media"
  region                 = "eu-west-1"
  store_region           = "eu-west-1"
  store_bucket_prefix    = "carlos-example-store-"
  deployment_bucket_name = module.buckets.deployment_bucket
  console_role_name      = module.host_ie.role_name
  console_role_arn       = module.host_ie.role_arn

  image_digest   = ""
  image_built_at = ""
  image_ffmpeg   = ""

  drill = var.media_engine_drill
}

variable "media_engine_drill" {
  type = object({
    endpoints_open        = bool
    foreign_principal_arn = string
  })
  default = null
}
```

Keep the module’s name `media_engine` and leave the variable’s default at
`null`. The endpoint drill relies on both.

The module attaches one customer-managed policy to the console’s role, so it
does not count toward IAM’s 10,240-character limit on that role’s inline
policies.

## Region

The engine must run in the same region as the deployment’s stores. If `region`
and `store_region` differ, the plan fails.

## Apply it in two steps

The image has to be pushed to a repository that the first apply creates.

1. Apply with `image_digest` empty. This creates everything except the task
   definitions, and `carlos_media_engine` stays empty. The `repository_url`
   output says where to push.
2. Build and push the image as `deploy/media-image/README.md` describes. Copy
   `digest`, `built_at` and `ffmpeg` from its `image.json` into `image_digest`,
   `image_built_at` and `image_ffmpeg`, then apply again.

## Connect the console

Set the console’s `CARLOS_MEDIA_ENGINE` to the `carlos_media_engine` output and
restart the console. If the cloud does not answer during that boot, conversion
stays off. The console retries the wiring in the background and turns
conversion on when the cloud answers. The console also needs
`CARLOS_STORE_CONVERSION=1` and a store backend in the engine’s region, account
and bucket prefix. While `CARLOS_MEDIA_ENGINE` is unset, the conversion API
answers 503.

The other outputs are `repository_url`, `cluster_arn` and `conversion_role_arn`.

## Before you turn it on

Keep conversion off in a deployment until all of these have been shown on that
deployment:

- Requests signed with an unrelated account’s credentials are refused at all
  four endpoints. `scripts/media-endpoint-drill.sh` runs this check.
- `codec` does not start before `deadline` is running, and does not start at
  all when `deadline` fails to start.
- The `deadline` container ends a task whose `codec` ignores every signal and
  tries to kill the timer, with the console stopped.
- A real conversion’s source and result transfers resolve and complete, and a
  task pulls its image from ECR. The DNS firewall trusts the redirects AWS
  answers for the allowed names, and only these checks prove those names work.

## Change the image

1. Set `image_digest`, `image_built_at` and `image_ffmpeg` to the new image’s
   values and apply. The old task definition revisions stay active, so a running
   console keeps converting on them.
2. Set each console’s `CARLOS_MEDIA_ENGINE` to the new `carlos_media_engine`
   output. A console moves to the new revisions at its next restart.
3. Once every console has stopped referencing the old revisions, retire them
   with `aws ecs deregister-task-definition`. OpenTofu no longer tracks them, so
   it will not do this for you.

## Roll back

Follow the same steps with the previous image’s three values. A console keeps
launching the image it was started with, so a rollback takes effect only when
that console restarts on the new output.

## The endpoint drill

`drill` stays `null` everywhere except on dev while the drill script runs. The
script sets it, changes only the four endpoint policies and the repository
policy, and sets it back to `null` when it finishes.

## Removing the module

The DNS firewall’s association with the VPC has mutation protection on, so
`tofu destroy` cannot remove it. Turn that protection off first. Task definition
revisions stay active after a destroy, so deregister them afterwards.
