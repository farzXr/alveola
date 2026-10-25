# Модульные проверки модуля кластера без облака (R2.1.1): поставщики
# заменены заглушками (mock_provider), каждый прогон — `tofu plan`.
# Запуск: make lint-tofu (tofu test в каталоге модуля).

mock_provider "selectel" {}

mock_provider "aws" {
  alias = "objects"
}

mock_provider "aws" {
  alias = "backup"
}

variables {
  name         = "alveola-prod"
  project_id   = "a07abc12310546f1b9291ab3013a7d75"
  region       = "ru-6"
  cluster_type = "HIGH_AVAILABILITY_MULTI_AZ"
  zones        = ["ru-6a", "ru-6b", "ru-6c"]
  node = {
    cpus      = 8
    ram_mb    = 32768
    volume_gb = 100
  }
  nodes_per_zone = 3
  backup_region  = "ru-1"
  buckets = {
    backups  = "alveola-backups-prod"
    firmware = "alveola-firmware"
    exports  = "alveola-exports"
  }
}

# prod: многозонный тип, Calico, по группе узлов на сегмент с томом своего
# сегмента; копии — с блокировкой Compliance на 35 суток.
run "prod_three_zones" {
  command = plan

  assert {
    condition     = selectel_mks_cluster_v1.this.cluster_type == "HIGH_AVAILABILITY_MULTI_AZ"
    error_message = "prod — многозонный кластер"
  }
  assert {
    condition     = selectel_mks_cluster_v1.this.cni_type == "CALICO"
    error_message = "CNI — Calico (R2.0.2)"
  }
  assert {
    condition     = length(selectel_mks_nodegroup_v1.zone) == 3
    error_message = "по группе узлов на каждый из трёх сегментов"
  }
  assert {
    condition     = toset([for g in selectel_mks_nodegroup_v1.zone : g.availability_zone]) == toset(["ru-6a", "ru-6b", "ru-6c"])
    error_message = "группы — в сегментах ru-6a, ru-6b, ru-6c"
  }
  assert {
    condition     = alltrue([for z, g in selectel_mks_nodegroup_v1.zone : g.volume_type == "fast.${z}"])
    error_message = "том узла — в сегменте своей группы"
  }
  assert {
    condition     = alltrue([for z, g in selectel_mks_nodegroup_v1.zone : g.labels["alveola.ru/nodegroup"] == z])
    error_message = "метка группы узлов — сегмент"
  }
  assert {
    condition     = sum([for g in selectel_mks_nodegroup_v1.zone : g.nodes_count]) == 9
    error_message = "9 узлов prod (12, раздел 3)"
  }
  assert {
    condition     = selectel_mks_cluster_v1.this.enable_patch_version_auto_upgrade
    error_message = "у отказоустойчивого кластера патч-версии обновляются в окне"
  }
  assert {
    condition     = aws_s3_bucket.backups.object_lock_enabled
    error_message = "бакет копий — с блокировкой объектов"
  }
  assert {
    condition     = one(one(aws_s3_bucket_object_lock_configuration.backups.rule).default_retention).mode == "COMPLIANCE"
    error_message = "блокировка копий — Compliance"
  }
  assert {
    condition     = one(one(aws_s3_bucket_object_lock_configuration.backups.rule).default_retention).days == 35
    error_message = "срок блокировки копий — 35 суток (M-73)"
  }
  assert {
    condition     = one(aws_s3_bucket_versioning.firmware.versioning_configuration).status == "Enabled"
    error_message = "образы прошивки — с версионированием"
  }
}

# staging и кластер восстановления — тот же модуль в ru-1.
run "staging_ru1" {
  command = plan

  variables {
    name           = "alveola-staging"
    region         = "ru-1"
    cluster_type   = "HIGH_AVAILABILITY"
    zones          = ["ru-1a"]
    nodes_per_zone = 3
    node = {
      cpus      = 4
      ram_mb    = 16384
      volume_gb = 50
    }
    buckets = {
      backups  = "alveola-backups-staging"
      firmware = "alveola-firmware-staging"
      exports  = "alveola-exports-staging"
    }
  }

  assert {
    condition     = keys(selectel_mks_nodegroup_v1.zone) == ["ru-1a"]
    error_message = "staging — одна группа в ru-1a"
  }
  assert {
    condition     = selectel_mks_cluster_v1.this.region == "ru-1"
    error_message = "staging — пул ru-1"
  }
}

run "basic_cluster_without_patch_upgrade" {
  command = plan

  variables {
    region       = "ru-1"
    cluster_type = "BASIC"
    zones        = ["ru-1a"]
  }

  assert {
    condition     = selectel_mks_cluster_v1.this.enable_patch_version_auto_upgrade == false
    error_message = "провайдер требует false у базового кластера"
  }
}

# Пулы вне РФ и пулы, по которым решение не принималось, отклоняются при
# plan — до обращения к API (12, раздел 7).
run "region_outside_russia_rejected" {
  command = plan

  variables {
    region       = "uz-1"
    cluster_type = "HIGH_AVAILABILITY"
    zones        = ["uz-1a"]
  }

  expect_failures = [var.region]
}

run "region_without_decision_rejected" {
  command = plan

  variables {
    region       = "ru-9"
    cluster_type = "HIGH_AVAILABILITY"
    zones        = ["ru-9a"]
  }

  expect_failures = [var.region]
}

run "backup_region_outside_russia_rejected" {
  command = plan

  variables {
    backup_region = "kz-1"
  }

  expect_failures = [var.backup_region]
}

# Многозонный тип — только ru-6 и только три сегмента.
run "multi_az_outside_ru6_rejected" {
  command = plan

  variables {
    region = "ru-1"
    zones  = ["ru-1a", "ru-1b", "ru-1c"]
  }

  expect_failures = [var.cluster_type]
}

run "multi_az_two_zones_rejected" {
  command = plan

  variables {
    zones = ["ru-6a", "ru-6b"]
  }

  expect_failures = [var.zones]
}

run "zone_of_other_pool_rejected" {
  command = plan

  variables {
    zones = ["ru-6a", "ru-6b", "ru-7a"]
  }

  expect_failures = [var.zones]
}

# Копии prod в регионе кластера при отказе региона недоступны.
run "prod_backups_in_same_region_rejected" {
  command = plan

  variables {
    backup_region = "ru-6"
  }

  expect_failures = [var.backup_region]
}

run "short_retention_rejected" {
  command = plan

  variables {
    buckets = {
      backups   = "alveola-backups-prod"
      firmware  = "alveola-firmware"
      exports   = "alveola-exports"
      retention = 7
    }
  }

  expect_failures = [var.buckets]
}
