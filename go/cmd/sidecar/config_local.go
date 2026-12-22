//go:build local
// +build local

package main

import "go.uber.org/zap"

var logLevel = zap.DebugLevel

var exchangeName = "topic_exchange"

// RabbitMQ is not exposed outside the cluster. Forward this port first:
// kubectl port-forward -n core svc/rabbitmq 30020:5672
var rabbitPort = "30020"
var rabbitDNS = "localhost"
var etcdEndpoints = "http://localhost:30005"
var grpcPort = 50051
