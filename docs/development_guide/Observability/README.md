# Observability
Observability is the ability to understand a system’s internal state from the data it produces—like logs, metrics, and traces. It’s essential in distributed systems (e.g., microservices, Kubernetes) for diagnosing issues, optimizing performance, and improving reliability. Unlike basic monitoring, which shows what’s wrong, observability reveals why it’s happening, enabling faster debugging and better system insights.

Key pillars of observability include:
- Logs: Time-stamped records of discrete events, useful for debugging and auditing.
- Metrics: Numeric values representing the state or behavior of a component over time, ideal for alerting and performance tracking. Prometheus is responsible for metric collection in DYNAMOS.
- Tracing: Records of request flows through systems, helping to pinpoint latency bottlenecks or failure points in distributed environments.

More information about specific topics can be found here:
- [Logs](./Logs.md)
- [Tracing](./Tracing.md)

## Centralized Observability
In DYNAMOS, observability is centralized using Grafana. To open the Grafana UI:

1. Forward the port. Keep this command running:
   ```sh
   kubectl port-forward -n core svc/grafana 30001:3000
   ```
2. Open http://localhost:30001/grafana/

The NetworkPolicies block the NodePort of Grafana. See [Network policies](../NetworkPolicies/README.md#limits).

### Logs
In Grafana, you can access logs by following these steps:
1. In the Grafana UI, go to Explore > Select Loki next to Outline
2. Create a query, such as using the Builder to select "app" and a component of DYNAMOS, such as "api-gateway"
3. Optionally you can add a filter, such as "Line contains" for ERROR or INFO
4. Execute the query and view the results

### Tracing
In Grafana, you can access the traces by following these steps:
1. In the Grafana UI, go to Explore > Select Jaeger next to Outline
2. Create a query by selecting Search as the Query type, and select a service like "api-gateway"
3. Execute the query and select a trace to display
Tip: open the traces in a new tab so that you can view the trace in full screen by closing the other menus and only opening the actual trace.

Alternatively, you can port-forward the Jaeger UI to view the logs, as explained in the [Tracing.md file](./Tracing.md)


## Other processes 
Some other processes that can be accessed are:

### RabbitMQ
RabbitMQ is not exposed outside the cluster. To open the management UI:

1. Forward the port. Keep this command running:
   ```sh
   kubectl port-forward -n core svc/rabbitmq 15672:15672
   ```
2. Show the password with `./dynamos-dev.sh tokens`. It is the value of `DYNAMOS_RABBITMQ_ADMIN_PASSWORD`.
3. Open http://localhost:15672/ and log in as `dynamos-admin`.

The UI shows the queues, the connections and the users.

### Etcd
The NetworkPolicies block the NodePort of etcd (30005). Forward the port first, and keep this command running:
```sh
kubectl port-forward -n core svc/etcd 2379:2379
```

Examples of useful commands:
```sh
# Get all keys
etcdctl --endpoints=http://localhost:2379 get --prefix "" --keys-only

# Delete jobs with a prefix, such as:
etcdctl --endpoints=http://localhost:2379 del /agents/jobs/SURF/jorrit.stutterheim --prefix

# Get a specific value based on a key (based on a prefix)
etcdctl --endpoints=http://localhost:2379 get --prefix "/agents/jobs/SURF"
```

## Kubernetes specific observability
The tool k9s is a great way to observe and debug the Kubernetes cluster and the processes running within it.

[Official Docs](https://k9scli.io/)
[K9s commands](https://k9scli.io/topics/commands/)
[K9s cheatsheet example](https://www.hackingnote.com/en/cheatsheets/k9s/)

Some additional useful features inlude:
- You can access logs by pressing "l" on a selected pod. Within the logs of k9s you can type / to go into filter mode and then you can find logs based on the text content. Exit with Esc.
- By pressing "d" on a pod, you can describe it and view contents like attached labels.
- You can open a shell for the pod by pressing "s". However, be careful, as changing things here could break the system.