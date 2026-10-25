output "cluster_id" {
  description = "Идентификатор кластера (kubeconfig — data selectel_mks_kubeconfig_v1 либо панель)"
  value       = selectel_mks_cluster_v1.this.id
}

output "kube_api_ip" {
  description = "Адрес API Kubernetes"
  value       = selectel_mks_cluster_v1.this.kube_api_ip
}

output "nodegroups" {
  description = "Группы узлов по сегментам: сегмент → идентификатор группы"
  value       = { for z, g in selectel_mks_nodegroup_v1.zone : z => g.id }
}

output "buckets" {
  description = "Бакеты окружения: копии (регион восстановления), образы прошивки, архивы выгрузок"
  value = {
    backups        = aws_s3_bucket.backups.bucket
    backups_region = var.backup_region
    firmware       = aws_s3_bucket.firmware.bucket
    exports        = aws_s3_bucket.exports.bucket
  }
}

output "observability_buckets" {
  description = "Бакеты стека наблюдаемости (R2.6.1): журналы Loki и трассы Tempo в рабочем пуле; null — не созданы"
  value = var.observability_buckets == null ? null : {
    logs   = aws_s3_bucket.logs[0].bucket
    traces = aws_s3_bucket.traces[0].bucket
    region = var.region
  }
}
