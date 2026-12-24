# Icons

These are icons of IBM's Carbon Design System, from `@carbon/icons`, under the Apache License 2.0: [`../static/vendor/carbon-icons-LICENSE.txt`](../static/vendor/carbon-icons-LICENSE.txt).

They're changed: `../vendor.sh` copies them from the package, removes the paths that Carbon marks `data-icon-path="inner-path"`, which it draws transparent for two-color use, and turns tabs into spaces. Don't edit them by hand: change the list in `vendor.sh` and run `make web-vendor`. [`docs/GUIDE.md`](../../../docs/GUIDE.md#icons) says where each is used.
