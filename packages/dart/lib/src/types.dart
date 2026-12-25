import 'int64.dart';
import 'json.dart';
import 'schema.dart' show maxSelectionFieldID, maxAPIID, maxParamID;
import 'schema_ids.dart' show checkSchemaID;

/// Three-state optional argument for generated inputs.
///
/// `absent` applies the server's missing-value rule. `present(null)`
/// supplies an explicit null for inputs that accept it.
class LuxoOptional<T> {
  final bool isPresent;
  final T? value;

  const LuxoOptional.absent() : isPresent = false, value = null;

  const LuxoOptional.present(this.value) : isPresent = true;
}

/// A field-selected output value.
///
/// [Selected.unselected] means the field was not requested. For nullable
/// fields, [Selected.value] may contain null to represent a selected null.
class Selected<T> {
  final bool isSelected;
  final T? _value;

  const Selected.unselected() : isSelected = false, _value = null;

  const Selected.value(T value) : isSelected = true, _value = value;

  T get value {
    if (!isSelected) {
      throw StateError('field was not selected');
    }
    return _value as T;
  }
}

enum TypeUsage { input, output, inputOutput, unused }

/// Static provenance read by the compiler from generated sum declarations.
final class LuxoSealedProjection {
  final String owner;
  final List<String> variants;
  const LuxoSealedProjection(this.owner, this.variants);
}

/// A generated case retains its wire owner, case name and stable tag.
final class LuxoSealedCaseProjection {
  final String owner;
  final String variant;
  final int tag;
  const LuxoSealedCaseProjection(this.owner, this.variant, this.tag);
}

/// A target-language alias still selects the original wire field.
final class LuxoSelectionFieldProjection {
  final String name;
  const LuxoSelectionFieldProjection(this.name);
}

TypeUsage? _typeUsageFromJson(Object? value) => switch (value) {
  'input' => TypeUsage.input,
  'output' => TypeUsage.output,
  'inputOutput' => TypeUsage.inputOutput,
  'unused' => TypeUsage.unused,
  _ => null,
};

/// Paginated list response.
class Page<T> {
  final List<T> items;
  final LuxoInt64 total;
  final LuxoInt64 page;
  final LuxoInt64 pageSize;

  const Page({
    required this.items,
    required this.total,
    required this.page,
    required this.pageSize,
  });

  /// Parse from JSON map with a per-item decoder.
  factory Page.fromJson(
    Map<String, dynamic> json,
    T Function(Map<String, dynamic>) fromJson,
  ) {
    return Page(
      items: (json['items'] as List)
          .map((e) => fromJson(e as Map<String, dynamic>))
          .toList(),
      total: luxoInt64FromJSON(json['total']),
      page: luxoInt64FromJSON(json['page']),
      pageSize: luxoInt64FromJSON(json['pageSize']),
    );
  }
}

/// Luxo schema definition (from introspection).
class LuxoSchema {
  final Map<String, LuxoModel> models;
  final Map<String, LuxoAPI> apis;
  final Map<String, LuxoEnum> enums;
  final Map<String, LuxoTypeDecl> types;
  final Map<String, LuxoSealed> sealeds;

  const LuxoSchema({
    required this.models,
    required this.apis,
    this.enums = const {},
    this.types = const {},
    this.sealeds = const {},
  });

  /// Validate the complete stable ID directory before generating files.
  void validateIDs() {
    for (final model in models.values) {
      _validateFieldIDs(model.fields, 'model ${model.name}');
    }
    for (final type in types.values) {
      _validateFieldIDs(type.fields, 'type ${type.name}');
    }
    for (final sealed in sealeds.values) {
      final tags = <int>{};
      for (final variant in sealed.variants) {
        checkSchemaID(
          variant.id,
          maxSelectionFieldID,
          tags,
          'sealed ${sealed.name}',
          variant.name,
        );
        final fields = <int>{};
        for (final field in variant.fields) {
          checkSchemaID(
            field.id,
            maxSelectionFieldID,
            fields,
            '${sealed.name}.${variant.name}',
            field.name,
          );
        }
      }
    }
    final seen = <int>{};
    for (final api in apis.values) {
      checkSchemaID(api.id, maxAPIID, seen, 'API', api.name);
      _validatePagination(api);
      final params = <int>{};
      for (final param in api.params) {
        checkSchemaID(
          param.id,
          maxParamID,
          params,
          'API ${api.name}',
          param.name,
        );
      }
    }
  }

  factory LuxoSchema.fromJson(Map<String, dynamic> json) {
    final models = <String, LuxoModel>{};
    final apis = <String, LuxoAPI>{};
    final enums = <String, LuxoEnum>{};
    final types = <String, LuxoTypeDecl>{};
    final sealeds = <String, LuxoSealed>{};
    if (json['models'] != null) {
      for (final e in (json['models'] as Map<String, dynamic>).entries) {
        models[e.key] = LuxoModel.fromJson(e.value as Map<String, dynamic>);
      }
    }
    if (json['apis'] != null) {
      for (final e in (json['apis'] as Map<String, dynamic>).entries) {
        apis[e.key] = LuxoAPI.fromJson(e.value as Map<String, dynamic>);
      }
    }
    if (json['enums'] != null) {
      for (final e in (json['enums'] as Map<String, dynamic>).entries) {
        enums[e.key] = LuxoEnum.fromJson(e.value as Map<String, dynamic>);
      }
    }
    if (json['types'] != null) {
      for (final e in (json['types'] as Map<String, dynamic>).entries) {
        types[e.key] = LuxoTypeDecl.fromJson(e.value as Map<String, dynamic>);
      }
    }
    if (json['sealeds'] != null) {
      for (final entry in (json['sealeds'] as Map<String, dynamic>).entries) {
        sealeds[entry.key] = LuxoSealed.fromJson(
          entry.value as Map<String, dynamic>,
        );
      }
    }
    return LuxoSchema(
      models: models,
      apis: apis,
      enums: enums,
      types: types,
      sealeds: sealeds,
    );
  }
}

void _validatePagination(LuxoAPI api) {
  if (!api.paginated) return;
  for (final name in const ['page', 'pageSize']) {
    final matches = api.params.where((param) => param.name == name);
    if (matches.length != 1 ||
        matches.single.type != 'Int' ||
        matches.single.nullable ||
        matches.single.isList) {
      throw FormatException(
        'API ${api.name} pagination requires a numbered non-null Int parameter $name',
      );
    }
  }
}

void _validateFieldIDs(List<LuxoField> fields, String owner) {
  final seen = <int>{};
  for (final field in fields) {
    checkSchemaID(field.id, maxSelectionFieldID, seen, owner, field.name);
  }
}

class LuxoEnum {
  final String name;
  final List<String> values;
  final String? module;
  final String? description;
  const LuxoEnum({
    required this.name,
    required this.values,
    this.module,
    this.description,
  });
  factory LuxoEnum.fromJson(Map<String, dynamic> json) => LuxoEnum(
    name: json['name'] as String,
    values: List<String>.from(json['values'] as List),
    module: json['module'] as String?,
    description: json['description'] as String?,
  );
}

class LuxoTypeDecl {
  final String name;
  final TypeUsage? usage;
  final List<LuxoField> fields;
  final String? module;
  final String? description;
  final List<String> directives;
  const LuxoTypeDecl({
    required this.name,
    this.usage,
    required this.fields,
    this.module,
    this.description,
    this.directives = const [],
  });
  factory LuxoTypeDecl.fromJson(Map<String, dynamic> json) => LuxoTypeDecl(
    name: json['name'] as String,
    usage: _typeUsageFromJson(json['usage']),
    fields: (json['fields'] as List)
        .map((e) => LuxoField.fromJson(e as Map<String, dynamic>))
        .toList(),
    module: json['module'] as String?,
    description: json['description'] as String?,
    directives: _schemaDirectives(json['directives'] as List?),
  );
}

class LuxoSealed {
  final String name;
  final String? module;
  final TypeUsage? usage;
  final String? description;
  final List<LuxoSealedVariant> variants;
  const LuxoSealed({
    required this.name,
    required this.variants,
    this.module,
    this.usage,
    this.description,
  });
  factory LuxoSealed.fromJson(Map<String, dynamic> json) => LuxoSealed(
    name: json['name'] as String,
    module: json['module'] as String?,
    usage: _typeUsageFromJson(json['usage']),
    description: json['description'] as String?,
    variants: (json['variants'] as List)
        .map(
          (value) => LuxoSealedVariant.fromJson(value as Map<String, dynamic>),
        )
        .toList(),
  );
}

class LuxoSealedVariant {
  final int id;
  final String name;
  final List<LuxoParam> fields;
  final String? description;
  const LuxoSealedVariant({
    required this.id,
    required this.name,
    required this.fields,
    this.description,
  });
  factory LuxoSealedVariant.fromJson(Map<String, dynamic> json) =>
      LuxoSealedVariant(
        id: json['id'] as int,
        name: json['name'] as String,
        fields: (json['fields'] as List)
            .map((value) => LuxoParam.fromJson(value as Map<String, dynamic>))
            .toList(),
        description: json['description'] as String?,
      );
}

class LuxoModel {
  final String name;
  final String? module;
  final TypeUsage? usage;
  final List<LuxoField> fields;
  final String? description;
  final List<String> directives;
  final Map<String, LuxoComputedSource> computedSources;
  final Map<String, LuxoViaPath> viaPaths;

  const LuxoModel({
    required this.name,
    this.module,
    this.usage,
    required this.fields,
    this.description,
    this.directives = const [],
    this.computedSources = const {},
    this.viaPaths = const {},
  });

  factory LuxoModel.fromJson(Map<String, dynamic> json) => LuxoModel(
    name: json['name'] as String,
    module: json['module'] as String?,
    usage: _typeUsageFromJson(json['usage']),
    fields: (json['fields'] as List)
        .map((e) => LuxoField.fromJson(e as Map<String, dynamic>))
        .toList(),
    description: json['description'] as String?,
    directives: _schemaDirectives(json['directives'] as List?),
    computedSources:
        (json['computedSources'] as Map<String, dynamic>?)?.map(
          (name, value) => MapEntry(
            name,
            LuxoComputedSource.fromJson(value as Map<String, dynamic>),
          ),
        ) ??
        const {},
    viaPaths:
        (json['viaPaths'] as Map<String, dynamic>?)?.map(
          (name, value) => MapEntry(
            name,
            LuxoViaPath.fromJson(value as Map<String, dynamic>),
          ),
        ) ??
        const {},
  );
}

class LuxoComputedSource {
  final String model;
  final String module;

  const LuxoComputedSource({required this.model, this.module = ''});

  factory LuxoComputedSource.fromJson(Map<String, dynamic> json) =>
      LuxoComputedSource(
        model: json['model'] as String,
        module: json['module'] as String? ?? '',
      );
}

class LuxoViaPath {
  final String collection;
  final String member;

  const LuxoViaPath({required this.collection, required this.member});

  factory LuxoViaPath.fromJson(Map<String, dynamic> json) => LuxoViaPath(
    collection: json['collection'] as String,
    member: json['member'] as String,
  );
}

typedef _FieldMetadata = ({
  bool computed,
  bool primaryKey,
  String? description,
  List<String> directives,
  String? relationKind,
  String? localKey,
  String? remoteKey,
  String? targetModule,
  String? module,
  String? foreignKey,
});

class LuxoField {
  final int id;
  final String name;
  final String type;
  final String? typeName;
  final bool nullable;
  final bool hasDefault;
  final bool isList;
  final bool relation;
  final _FieldMetadata? _metadata;

  bool get computed => _metadata?.computed ?? false;
  bool get primaryKey => _metadata?.primaryKey ?? false;
  String? get description => _metadata?.description;
  List<String> get directives => _metadata?.directives ?? const [];
  String? get relationKind => _metadata?.relationKind;
  String? get localKey => _metadata?.localKey;
  String? get remoteKey => _metadata?.remoteKey;
  String? get targetModule => _metadata?.targetModule;
  String? get module => _metadata?.module;
  String? get foreignKey => _metadata?.foreignKey;

  const LuxoField({
    required this.id,
    required this.name,
    required this.type,
    this.typeName,
    this.nullable = false,
    this.hasDefault = false,
    this.isList = false,
    this.relation = false,
    bool computed = false,
    bool primaryKey = false,
    String? description,
    List<String> directives = const [],
    String? relationKind,
    String? localKey,
    String? remoteKey,
    String? targetModule,
    String? module,
    String? foreignKey,
  }) : _metadata =
           computed ||
               primaryKey ||
               description != null ||
               !identical(directives, const <String>[]) ||
               relationKind != null ||
               localKey != null ||
               remoteKey != null ||
               targetModule != null ||
               module != null ||
               foreignKey != null
           ? (
               computed: computed,
               primaryKey: primaryKey,
               description: description,
               directives: directives,
               relationKind: relationKind,
               localKey: localKey,
               remoteKey: remoteKey,
               targetModule: targetModule,
               module: module,
               foreignKey: foreignKey,
             )
           : null;

  factory LuxoField.fromJson(Map<String, dynamic> json) {
    final id = json['id'] as int;
    final name = json['name'] as String;
    final type = json['type'] as String;
    // Skip optional lookups only when every key is accounted for.
    final size = json.length;
    final typeName = size == 3 ? null : json['typeName'] as String?;
    if (size == 3 || (size == 4 && typeName != null)) {
      return LuxoField(id: id, name: name, type: type, typeName: typeName);
    }
    return LuxoField(
      id: id,
      name: name,
      type: type,
      typeName: typeName,
      nullable: json['nullable'] as bool? ?? false,
      hasDefault: json['hasDefault'] as bool? ?? false,
      isList: json['isList'] as bool? ?? false,
      relation: json['relation'] as bool? ?? false,
      computed: json['computed'] as bool? ?? false,
      primaryKey: json['primaryKey'] as bool? ?? false,
      description: json['description'] as String?,
      directives: _schemaDirectives(json['directives'] as List?),
      relationKind: json['relationKind'] as String?,
      localKey: json['localKey'] as String?,
      remoteKey: json['remoteKey'] as String?,
      targetModule: json['targetModule'] as String?,
      module: json['module'] as String?,
      foreignKey: json['foreignKey'] as String?,
    );
  }
}

class LuxoAPI {
  final int id;
  final String name;
  final String module;
  final bool internal;
  final String? returnType;
  final bool returnList;
  final bool returnNullable;
  final bool paginated;
  final int? defaultPageSize;
  final bool stream;
  final List<LuxoParam> params;
  final LuxoQueryCapabilities? query;
  final bool deprecated;
  final String? deprecatedReason;
  final String? description;
  final List<String> directives;

  const LuxoAPI({
    required this.id,
    required this.name,
    required this.module,
    this.internal = false,
    this.returnType,
    this.returnList = false,
    this.returnNullable = false,
    this.paginated = false,
    this.defaultPageSize,
    this.stream = false,
    this.params = const [],
    this.query,
    this.deprecated = false,
    this.deprecatedReason,
    this.description,
    this.directives = const [],
  });

  factory LuxoAPI.fromJson(Map<String, dynamic> json) => LuxoAPI(
    id: json['id'] as int,
    name: json['name'] as String,
    module: json['module'] as String,
    internal: json['internal'] as bool? ?? false,
    returnType: json['returnType'] as String?,
    returnList: json['returnList'] as bool? ?? false,
    returnNullable: json['returnNullable'] as bool? ?? false,
    paginated: json['paginated'] as bool? ?? false,
    defaultPageSize: json['defaultPageSize'] as int?,
    stream: json['stream'] as bool? ?? false,
    deprecated: json['deprecated'] as bool? ?? false,
    deprecatedReason: json['deprecatedReason'] as String?,
    description: json['description'] as String?,
    directives: _schemaDirectives(json['directives'] as List?),
    query: json['query'] == null
        ? null
        : LuxoQueryCapabilities.fromJson(json['query'] as Map<String, dynamic>),
    params:
        (json['params'] as List?)
            ?.map((e) => LuxoParam.fromJson(e as Map<String, dynamic>))
            .toList() ??
        [],
  );
}

List<String> _schemaDirectives(List? values) =>
    values == null || values.isEmpty ? const [] : List<String>.from(values);

class LuxoQueryCapabilities {
  final List<LuxoQueryFilter> filters;
  final List<String> sorters;
  const LuxoQueryCapabilities({
    this.filters = const [],
    this.sorters = const [],
  });
  LuxoQueryCapabilities.fromJson(Map<String, dynamic> json)
    : filters = (json['filters'] as List? ?? [])
          .map((e) => LuxoQueryFilter.fromJson(e as Map<String, dynamic>))
          .toList(),
      sorters = (json['sorters'] as List? ?? []).cast<String>();
}

class LuxoQueryFilter {
  final String field;
  final String type;
  final List<String> operators;
  const LuxoQueryFilter({
    required this.field,
    required this.type,
    required this.operators,
  });
  LuxoQueryFilter.fromJson(Map<String, dynamic> json)
    : field = json['field'] as String,
      type = json['type'] as String,
      operators = (json['operators'] as List).cast<String>();
}

class LuxoParam {
  final int id;
  final String name;
  final String type;
  final String? typeName;
  final bool isList;
  final bool nullable;
  final bool hasDefault;
  final String? description;

  const LuxoParam({
    required this.id,
    required this.name,
    required this.type,
    this.typeName,
    this.isList = false,
    this.nullable = false,
    this.hasDefault = false,
    this.description,
  });

  factory LuxoParam.fromJson(Map<String, dynamic> json) => LuxoParam(
    id: json['id'] as int,
    name: json['name'] as String,
    type: json['type'] as String,
    typeName: json['typeName'] as String?,
    isList: json['isList'] as bool? ?? false,
    nullable: json['nullable'] as bool? ?? false,
    hasDefault: json['hasDefault'] as bool? ?? false,
    description: json['description'] as String?,
  );
}
