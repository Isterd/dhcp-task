# Protocol Documentation
<a name="top"></a>

## Table of Contents

- [dnsmgr/config/v1/config.proto](#dnsmgr_config_v1_config-proto)
    - [Backup](#dnsmgr-config-v1-Backup)
    - [Config](#dnsmgr-config-v1-Config)
    - [Listen](#dnsmgr-config-v1-Listen)
    - [Log](#dnsmgr-config-v1-Log)
  
- [Scalar Value Types](#scalar-value-types)



<a name="dnsmgr_config_v1_config-proto"></a>
<p align="right"><a href="#top">Top</a></p>

## dnsmgr/config/v1/config.proto



<a name="dnsmgr-config-v1-Backup"></a>

### Backup
Резервная копия состояния на отдельном диске.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| dir | [string](#string) |  | Каталог, куда смонтирован резервный диск. Обязателен, дефолта нет. Сам каталог сервис не создаёт; копия лежит в &lt;dir&gt;/dnsmgr/. |
| required | [bool](#bool) | optional | Отклонять запись, если резервная копия недоступна. По умолчанию true. |
| require_mountpoint | [bool](#bool) | optional | Считать резервную копию доступной, только если dir — точка монтирования (st_dev отличается от родителя). По умолчанию true. |






<a name="dnsmgr-config-v1-Config"></a>

### Config
Конфигурация dnsmgrd. Загружается из YAML (YAML → JSON → protojson),
незаданные поля заполняются дефолтами, затем конфиг проверяется
protovalidate. Правила ниже относятся к конфигу после применения дефолтов.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| node_id | [string](#string) |  | Идентификатор узла, записывается в состояние. По умолчанию — hostname (до 64 символов, HOST_NAME_MAX). |
| max_servers | [uint32](#uint32) | optional | Максимальное число DNS-серверов в desired. По умолчанию 3. Больше трёх не допускается: glibc использует только первые три (MAXNS). optional: явный 0 должен отклоняться, а не заменяться дефолтом. |
| resolv_conf_path | [string](#string) |  | Путь к управляемому resolv.conf. По умолчанию /etc/resolv.conf. |
| apply_mode | [string](#string) |  | Способ записи resolv.conf: auto — rename, при EBUSY/EXDEV (bind mount) запись на месте; rename — только rename; inplace — всегда на месте. По умолчанию auto. |
| bootstrap_from_resolv_conf | [bool](#bool) |  | Импортировать nameserver&#39;ы из resolv.conf при первом запуске (нет ни одной валидной копии состояния). По умолчанию false. |
| state_dir | [string](#string) |  | Каталог основной копии состояния (системный диск). По умолчанию /var/lib/dnsmgr. |
| backup | [Backup](#dnsmgr-config-v1-Backup) |  | Резервная копия состояния. |
| drift_policy | [string](#string) |  | Политика при расхождении resolv.conf с desired: report — только показывать; enforce — возвращать desired с экспоненциальным backoff. По умолчанию report. |
| debounce | [google.protobuf.Duration](#google-protobuf-Duration) |  | Пауза после последнего события файловой системы перед чтением resolv.conf. По умолчанию 0.2s. |
| rescan_interval | [google.protobuf.Duration](#google-protobuf-Duration) |  | Период полного перечитывания resolv.conf и проверки резервного диска. По умолчанию 30s. |
| listen | [Listen](#dnsmgr-config-v1-Listen) |  | Слушатели gRPC. |
| log | [Log](#dnsmgr-config-v1-Log) |  | Логирование. |






<a name="dnsmgr-config-v1-Listen"></a>

### Listen
Слушатели gRPC.


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| unix_socket | [string](#string) |  | Путь к unix socket. По умолчанию /run/dnsmgr/grpc.sock. |
| unix_socket_mode | [string](#string) |  | Права на unix socket, восьмеричная строка. По умолчанию &#34;0600&#34;. |
| tcp_address | [string](#string) |  | Адрес TCP-слушателя host:port; пусто — выключен. TLS не поддерживается. |
| reflection | [bool](#bool) |  | Включить gRPC reflection. По умолчанию false. |






<a name="dnsmgr-config-v1-Log"></a>

### Log
Логирование (log/slog).


| Field | Type | Label | Description |
| ----- | ---- | ----- | ----------- |
| level | [string](#string) |  | Уровень: debug, info, warn, error. По умолчанию info. |
| format | [string](#string) |  | Формат: text или json. По умолчанию text. |





 

 

 

 



## Scalar Value Types

| .proto Type | Notes | C++ | Java | Python | Go | C# | PHP | Ruby |
| ----------- | ----- | --- | ---- | ------ | -- | -- | --- | ---- |
| <a name="double" /> double |  | double | double | float | float64 | double | float | Float |
| <a name="float" /> float |  | float | float | float | float32 | float | float | Float |
| <a name="int32" /> int32 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint32 instead. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="int64" /> int64 | Uses variable-length encoding. Inefficient for encoding negative numbers – if your field is likely to have negative values, use sint64 instead. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="uint32" /> uint32 | Uses variable-length encoding. | uint32 | int | int/long | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="uint64" /> uint64 | Uses variable-length encoding. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum or Fixnum (as required) |
| <a name="sint32" /> sint32 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int32s. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sint64" /> sint64 | Uses variable-length encoding. Signed int value. These more efficiently encode negative numbers than regular int64s. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="fixed32" /> fixed32 | Always four bytes. More efficient than uint32 if values are often greater than 2^28. | uint32 | int | int | uint32 | uint | integer | Bignum or Fixnum (as required) |
| <a name="fixed64" /> fixed64 | Always eight bytes. More efficient than uint64 if values are often greater than 2^56. | uint64 | long | int/long | uint64 | ulong | integer/string | Bignum |
| <a name="sfixed32" /> sfixed32 | Always four bytes. | int32 | int | int | int32 | int | integer | Bignum or Fixnum (as required) |
| <a name="sfixed64" /> sfixed64 | Always eight bytes. | int64 | long | int/long | int64 | long | integer/string | Bignum |
| <a name="bool" /> bool |  | bool | boolean | boolean | bool | bool | boolean | TrueClass/FalseClass |
| <a name="string" /> string | A string must always contain UTF-8 encoded or 7-bit ASCII text. | string | String | str/unicode | string | string | string | String (UTF-8) |
| <a name="bytes" /> bytes | May contain any arbitrary sequence of bytes. | string | ByteString | str | []byte | ByteString | string | String (ASCII-8BIT) |

