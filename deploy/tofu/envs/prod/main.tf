# prod R2 (ОВ-6, R2.0.1): отказоустойчивый многозонный кластер в пуле ru-6
# (Москва, сегменты ru-6a/ru-6b/ru-6c — три ЦОД разных зон доступности),
# копии — в ru-1 (Санкт-Петербург, регион восстановления).
#
#   cd deploy/tofu/envs/prod
#   tofu init -backend-config=../backend.hcl   # бакет состояния, ключ — ниже
#   TF_VAR_selectel_password=… AWS_ACCESS_KEY_ID=… AWS_SECRET_ACCESS_KEY=… tofu plan
#
# Ключи S3 (AWS_*) — сервисного пользователя с ролью «администратор
# объектного хранилища» проекта; пароль сервисного пользователя Selectel —
# только в переменной окружения, в репозиторий и в секреты GitHub не
# попадает (NFR-SEC-3): облачные ресурсы применяет администратор со своей
# машины, а не конвейер.
terraform {
  required_version = ">= 1.9.0"

  required_providers {
    selectel = {
      source  = "selectel/selectel"
      version = "~> 8.6.0"
    }
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.68.0"
    }
  }

  # Состояние — в бакете ru-1 (регион восстановления: модуль восстановления
  # должен быть доступен при отказе ru-6). Бакет, адрес и ключи —
  # ../backend.hcl.example.
  backend "s3" {
    key = "prod/terraform.tfstate"
  }
}

provider "selectel" {
  domain_name = var.selectel_domain_name
  username    = var.selectel_username
  password    = var.selectel_password
  auth_region = "ru-6"
  auth_url    = "https://cloud.api.selcloud.ru/identity/v3/"
}

# Рабочие объекты — в пуле кластера.
provider "aws" {
  alias  = "objects"
  region = "ru-6"
  endpoints {
    s3 = "https://s3.ru-6.storage.selcloud.ru"
  }
  skip_credentials_validation = true
  skip_region_validation      = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
}

provider "aws" {
  alias  = "backup"
  region = "ru-1"
  endpoints {
    s3 = "https://s3.ru-1.storage.selcloud.ru"
  }
  skip_credentials_validation = true
  skip_region_validation      = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
}

module "cluster" {
  source = "../../modules/cluster"

  providers = {
    aws.objects = aws.objects
    aws.backup  = aws.backup
  }

  name         = "alveola-prod"
  project_id   = var.project_id
  region       = "ru-6"
  cluster_type = "HIGH_AVAILABILITY_MULTI_AZ"
  zones        = ["ru-6a", "ru-6b", "ru-6c"]
  # 12-deployment-plan.md, раздел 3: около 60 vCPU и 175 ГБ в запросах —
  # 9 узлов 8 vCPU / 32 ГБ (по три в сегменте): при отказе сегмента шесть
  # оставшихся держат запросы без вытеснения сервисов на пути тревоги.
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
  # Журналы Loki и трассы Tempo (R2.6.1, deploy/observability).
  observability_buckets = {
    logs   = "alveola-logs-prod"
    traces = "alveola-traces-prod"
  }
}
