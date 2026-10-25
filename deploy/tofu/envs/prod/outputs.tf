output "cluster" {
  description = "Кластер и бакеты окружения: идентификатор, адрес API, группы узлов по сегментам, имена бакетов"
  value = {
    id          = module.cluster.cluster_id
    kube_api_ip = module.cluster.kube_api_ip
    nodegroups  = module.cluster.nodegroups
    buckets     = module.cluster.buckets
  }
}
