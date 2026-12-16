# mono-service

Shared chart for HTTP services. Generate per-service values from the repository root:

```sh
mono deploy-values api --image registry.example/api:v1 > /tmp/api-values.yaml
helm template release-api ./charts/mono-service -f /tmp/api-values.yaml
```

The chart creates a release-scoped Deployment and ClusterIP Service. `service.name` and `image` are required; the service identity and Helm release name form stable labels and resource names. Image changes do not alter selectors.
