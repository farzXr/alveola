# Допустимые пулы — ru-1, ru-3 (Санкт-Петербург), ru-6, ru-7 (Москва):
# ОВ-6, R2.0.1; 12-deployment-plan.md, раздел 7. Пулы вне РФ (uz-*, kz-1,
# ke-1) стоят в тех же списках панели и API, поэтому ограничение — проверкой
# переменной: ошибка на `tofu plan`, до обращения к API провайдера.

variable "name" {
  description = "Имя кластера; входит в имена групп узлов, балансировщиков и томов"
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{2,30}[a-z0-9]$", var.name))
    error_message = "name: строчные латинские буквы, цифры и дефис, 4–32 символа."
  }
}

variable "project_id" {
  description = "Идентификатор проекта Selectel, в котором создаётся кластер"
  type        = string
}

variable "region" {
  description = "Пул кластера: ru-6 — prod (многозонный), ru-1 — staging и восстановление"
  type        = string

  validation {
    condition     = contains(["ru-1", "ru-3", "ru-6", "ru-7"], var.region)
    error_message = "region: допустимы только пулы РФ, по которым принято решение ОВ-6 (ru-1, ru-3, ru-6, ru-7)."
  }
}

variable "cluster_type" {
  description = "Тип кластера Selectel: HIGH_AVAILABILITY_MULTI_AZ (prod), HIGH_AVAILABILITY или BASIC"
  type        = string

  validation {
    condition     = contains(["BASIC", "HIGH_AVAILABILITY", "HIGH_AVAILABILITY_MULTI_AZ"], var.cluster_type)
    error_message = "cluster_type: BASIC, HIGH_AVAILABILITY или HIGH_AVAILABILITY_MULTI_AZ."
  }

  # Многозонный тип в РФ есть только в ru-6 (R2.0.1, раздел 1.3): в пулах
  # Санкт-Петербурга сегменты — стойки одного ЦОД.
  validation {
    condition     = var.cluster_type != "HIGH_AVAILABILITY_MULTI_AZ" || var.region == "ru-6"
    error_message = "cluster_type: HIGH_AVAILABILITY_MULTI_AZ — только в пуле ru-6."
  }
}

variable "zones" {
  description = "Сегменты пула для групп узлов: по одной группе на сегмент"
  type        = list(string)

  validation {
    condition     = length(var.zones) > 0 && alltrue([for z in var.zones : can(regex("^${var.region}[a-z]$", z))])
    error_message = "zones: сегменты пула region (например, ru-6a), хотя бы один."
  }

  validation {
    condition     = length(distinct(var.zones)) == length(var.zones)
    error_message = "zones: сегменты не повторяются."
  }

  # Многозонный кластер — ровно три сегмента: ни одна зона не держит больше
  # половины экземпляров кворума (12, раздел 1).
  validation {
    condition     = var.cluster_type != "HIGH_AVAILABILITY_MULTI_AZ" || length(var.zones) == 3
    error_message = "zones: многозонный кластер — три сегмента."
  }
}

variable "kube_version" {
  description = "Версия Kubernetes (провайдер поддерживает 1.34–1.36; 13a, раздел 2.2)"
  type        = string
  default     = "1.35.4"

  validation {
    condition     = can(regex("^1\\.3[4-6]\\.[0-9]+$", var.kube_version))
    error_message = "kube_version: 1.34.x–1.36.x."
  }
}

variable "node" {
  description = "Узел рабочей группы: vCPU, память (МБ), загрузочный том (ГБ) и его тип"
  type = object({
    cpus        = number
    ram_mb      = number
    volume_gb   = number
    volume_type = optional(string, "fast")
  })

  validation {
    condition     = contains(["fast", "universal", "basic"], var.node.volume_type)
    error_message = "node.volume_type: fast, universal или basic."
  }
}

variable "nodes_per_zone" {
  description = "Узлов в группе каждого сегмента"
  type        = number

  validation {
    condition     = var.nodes_per_zone >= 1 && floor(var.nodes_per_zone) == var.nodes_per_zone
    error_message = "nodes_per_zone: целое не меньше 1."
  }
}

variable "maintenance_window_start" {
  description = "Начало окна обслуживания кластера, UTC (чч:мм:сс)"
  type        = string
  # 02:00 МСК — вне часов реакции R2 (08:00–23:00, ОВ-9).
  default = "23:00:00"
}

variable "backup_region" {
  description = "Пул бакетов копий и архива журнала предзаписи — регион восстановления"
  type        = string

  validation {
    condition     = contains(["ru-1", "ru-3", "ru-6", "ru-7"], var.backup_region)
    error_message = "backup_region: допустимы только пулы РФ (ru-1, ru-3, ru-6, ru-7)."
  }

  # Копия в регионе кластера при отказе региона недоступна (12, раздел 4):
  # для многозонного prod регион копий — другой.
  validation {
    condition     = var.cluster_type != "HIGH_AVAILABILITY_MULTI_AZ" || var.backup_region != var.region
    error_message = "backup_region: копии prod — в другом регионе, чем кластер (ОВ-6: ru-1)."
  }
}

variable "buckets" {
  description = "Имена бакетов окружения: копии (backup_region, с Object Lock), образы прошивки и архивы выгрузок (рабочий пул)"
  type = object({
    backups   = string
    firmware  = string
    exports   = string
    retention = optional(number, 35)
  })

  validation {
    condition = alltrue([for b in [var.buckets.backups, var.buckets.firmware, var.buckets.exports] :
    can(regex("^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$", b))])
    error_message = "buckets: имена бакетов S3 — строчные буквы, цифры, дефис, 3–63 символа."
  }

  # Срок хранения копий — 35 суток (M-73); меньше — нарушение обещания.
  validation {
    condition     = var.buckets.retention >= 35
    error_message = "buckets.retention: не меньше 35 суток (M-73)."
  }
}

variable "labels" {
  description = "Дополнительные метки узлов всех групп"
  type        = map(string)
  default     = {}
}

# Бакеты стека наблюдаемости (R2.6.1, observability.tf). null — бакеты не
# создаются (окружение без кластерного стека).
variable "observability_buckets" {
  description = "Имена бакетов стека наблюдаемости в рабочем пуле: журналы Loki и трассы Tempo; null — не создавать"
  type = object({
    logs   = string
    traces = string
  })
  default = null

  validation {
    condition = var.observability_buckets == null || alltrue([for b in [try(var.observability_buckets.logs, ""), try(var.observability_buckets.traces, "")] :
    can(regex("^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$", b))])
    error_message = "observability_buckets: имена бакетов S3 — строчные буквы, цифры, дефис, 3–63 символа."
  }
}
