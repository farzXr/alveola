locals {
  # Базовый кластер Selectel не поддерживает автообновление патч-версий —
  # провайдер требует false; у отказоустойчивых типов оно включено:
  # обновление идёт в окне обслуживания по одному мастеру.
  patch_auto_upgrade = var.cluster_type != "BASIC"

  # Метки узлов: группа (сегмент) — для правил размещения, которым мало
  # topology.kubernetes.io/zone (её ставит сам Managed Kubernetes по
  # сегменту группы, 12, раздел 1).
  node_labels = { for z in var.zones : z => merge(var.labels, {
    "alveola.ru/nodegroup" = z
  }) }
}

resource "selectel_mks_cluster_v1" "this" {
  name         = var.name
  project_id   = var.project_id
  region       = var.region
  kube_version = var.kube_version
  cluster_type = var.cluster_type
  # CNI — Calico (R2.0.2, раздел 1.4): исполняет сетевые политики
  # Kubernetes с запретом по умолчанию, а istio-cni сетки ambient
  # подключается цепочкой к его конфигурации CNI. Смена CNI пересоздаёт
  # кластер.
  cni_type = "CALICO"

  enable_autorepair                 = true
  enable_patch_version_auto_upgrade = local.patch_auto_upgrade
  maintenance_window_start          = var.maintenance_window_start
  # Журнал аудита API Kubernetes — доступ к Secret и права конвейера
  # (R1.8.1) расследуются по нему.
  enable_audit_logs = true
}

# Группа узлов на каждый сегмент: отказ сегмента (ЦОД своей зоны
# доступности) выводит из работы одну группу, а не кластер. Автомасштаб
# выключен: компоненты с состоянием масштабируются операцией обслуживания
# (12, раздел 3.0), и ёмкость задаётся явно.
resource "selectel_mks_nodegroup_v1" "zone" {
  for_each = toset(var.zones)

  cluster_id        = selectel_mks_cluster_v1.this.id
  project_id        = var.project_id
  region            = var.region
  availability_zone = each.key
  nodes_count       = var.nodes_per_zone
  cpus              = var.node.cpus
  ram_mb            = var.node.ram_mb
  volume_gb         = var.node.volume_gb
  volume_type       = "${var.node.volume_type}.${each.key}"
  labels            = local.node_labels[each.key]

  install_nvidia_device_plugin = false
  enable_autoscale             = false
  # Узлы группы — на разных физических серверах сегмента.
  affinity_policy = "soft-anti-affinity"
}
