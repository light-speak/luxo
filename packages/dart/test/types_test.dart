import 'dart:collection';
import 'dart:convert';
import 'dart:io';

import 'package:test/test.dart';
import 'package:luxo_client/src/types.dart';

final class _CountingFieldMap extends MapView<String, Object?> {
  _CountingFieldMap(super.map);
  int reads = 0;

  @override
  Object? operator [](Object? key) {
    reads++;
    return super[key];
  }
}

void main() {
  test('sealed metadata preserves variant and payload ID namespaces', () {
    final fixture = jsonDecode(
      File('../../pkg/lux/codec/testdata/sealed-v1.json').readAsStringSync(),
    ) as Map<String, dynamic>;
    final schema = LuxoSchema.fromJson(
      fixture['schema'] as Map<String, dynamic>,
    );
    final owner = schema.sealeds['Outcome']!;
    expect(owner.name, 'Outcome');
    expect(owner.variants.map((variant) => variant.id), [1, 2, 3, 4]);
    expect(owner.variants[1].fields.single.hasDefault, isTrue);
    expect(owner.variants[3].fields.last.isList, isTrue);
    schema.validateIDs();
  });
  test('Schema enum values validate eagerly and own their list', () {
    for (final value in [null, false, true, 0, 7, [], {}]) {
      expect(
        () => LuxoEnum.fromJson({
          'name': 'State',
          'values': [value],
        }),
        throwsA(isA<TypeError>()),
      );
    }
    final source = ['READY', '0'];
    final parsed = LuxoEnum.fromJson({'name': 'State', 'values': source});
    source[0] = 'CHANGED';
    expect(parsed.values, ['READY', '0']);
    expect(
      LuxoEnum.fromJson({'name': 'State', 'values': <String>[]}).values,
      isEmpty,
    );
  });

  test('Schema member strings reject malformed JSON values', () {
    final missing = Object();
    for (final target in ['model', 'type', 'param']) {
      for (final member in ['name', 'type', 'typeName']) {
        final values = member == 'typeName'
            ? [false, true, 0, 7, [], {}]
            : [missing, null, false, true, 0, 7, [], {}];
        for (final value in values) {
          final field = <String, Object?>{
            'id': 1,
            'name': 'value',
            'type': 'String',
            member: value,
          };
          if (identical(value, missing)) field.remove(member);
          final schema = <String, Object?>{
            'models': <String, Object?>{},
            'types': <String, Object?>{},
            'apis': <String, Object?>{},
          };
          if (target == 'param') {
            schema['apis'] = {
              'read': {
                'id': 1,
                'name': 'read',
                'module': 'test',
                'params': [field],
              },
            };
          } else {
            schema[target == 'model' ? 'models' : 'types'] = {
              'Payload': {
                'name': 'Payload',
                'fields': [field],
              },
            };
          }
          expect(
            () => LuxoSchema.fromJson(schema),
            throwsA(isA<TypeError>()),
            reason: '$target.$member=$value',
          );
          field.remove(member);
          if (member != 'typeName')
            field[member] = member == 'name' ? 'value' : 'String';
          expect(() => LuxoSchema.fromJson(schema), returnsNormally);
        }
      }
    }
  });

  test('Schema flags reject non-boolean JSON metadata', () {
    final groups = {
      'api': [
        'internal',
        'returnList',
        'returnNullable',
        'paginated',
        'stream',
        'deprecated',
      ],
      'field': [
        'nullable',
        'isList',
        'relation',
        'hasDefault',
        'computed',
        'primaryKey',
      ],
      'param': ['nullable', 'isList', 'hasDefault'],
    };
    for (final group in groups.entries) {
      for (final flag in group.value) {
        for (final value in [true, false, 'true', 'false', 0, 1, [], {}]) {
          final metadata = {
            'id': 1,
            'name': 'value',
            'type': 'String',
            if (group.key == 'api') 'module': 'test',
            flag: value,
          };
          Object parse() => switch (group.key) {
            'api' => LuxoAPI.fromJson(metadata),
            'field' => LuxoField.fromJson(metadata),
            _ => LuxoParam.fromJson(metadata),
          };
          expect(
            parse,
            value is bool ? returnsNormally : throwsA(isA<TypeError>()),
            reason: '${group.key}.$flag=$value',
          );
        }
      }
    }
  });

  test(
    'Schema numbering preserves sparse maxima and independent namespaces',
    () {
      final schema = LuxoSchema(
        models: {
          'Item': LuxoModel(
            name: 'Item',
            fields: [LuxoField(id: 65535, name: 'id', type: 'Int')],
          ),
        },
        types: {
          'Input': LuxoTypeDecl(
            name: 'Input',
            fields: [LuxoField(id: 65535, name: 'id', type: 'Int')],
          ),
        },
        apis: {
          for (final id in [1, 2147483647])
            'read$id': LuxoAPI(
              id: id,
              name: 'read$id',
              module: 'test',
              params: [LuxoParam(id: 2147483645, name: 'value', type: 'Int')],
            ),
        },
      );
      schema.validateIDs();
      expect(schema.models['Item']!.fields.single.id, 65535);
      expect(schema.apis['read2147483647']!.id, 2147483647);
    },
  );
  test('Pagination rejects invalid types and duplicate parameter names', () {
    for (final invalid in [
      [
        {'id': 7, 'name': 'page', 'type': 'String'},
      ],
      [
        {'id': 7, 'name': 'page', 'type': 'Int', 'nullable': true},
      ],
      [
        {'id': 7, 'name': 'page', 'type': 'Int', 'isList': true},
      ],
      [
        {'id': 7, 'name': 'page', 'type': 'Int'},
        {'id': 8, 'name': 'page', 'type': 'Int'},
      ],
    ]) {
      final schema = LuxoSchema.fromJson({
        'models': <String, Object?>{},
        'apis': {
          'browse': {
            'id': 1,
            'name': 'browse',
            'module': 'test',
            'paginated': true,
            'params': [
              ...invalid,
              {'id': 9, 'name': 'pageSize', 'type': 'Int'},
            ],
          },
        },
      });
      expect(schema.validateIDs, throwsFormatException);
    }
  });
  group('Page', () {
    test('fromJson parses correctly', () {
      final json = {
        'items': [
          {'id': 1, 'name': 'Alice'},
          {'id': 2, 'name': 'Bob'},
        ],
        'total': 10,
        'page': 1,
        'pageSize': 2,
      };
      final page = Page.fromJson(json, (e) => e);
      expect(page.items.length, equals(2));
      expect(page.total, equals(10));
      expect(page.page, equals(1));
      expect(page.pageSize, equals(2));
      expect(page.items[0]['name'], equals('Alice'));
    });

    test('fromJson with empty items', () {
      final json = {'items': [], 'total': 0, 'page': 1, 'pageSize': 10};
      final page = Page.fromJson(json, (e) => e);
      expect(page.items, isEmpty);
      expect(page.total, equals(0));
    });
  });

  group('LuxoField', () {
    test('fromJson with all fields', () {
      final field = LuxoField.fromJson({
        'id': 1,
        'name': 'owner',
        'type': 'Model',
        'typeName': 'User',
        'nullable': true,
        'isList': true,
        'relation': true,
        'relationKind': 'belongsTo',
        'localKey': 'ownerId',
        'remoteKey': 'id',
        'targetModule': 'identity',
        'module': 'accounts',
        'foreignKey': 'ownerId',
      });
      expect(field.id, equals(1));
      expect(field.name, equals('owner'));
      expect(field.type, equals('Model'));
      expect(field.typeName, equals('User'));
      expect(field.nullable, isTrue);
      expect(field.isList, isTrue);
      expect(field.relation, isTrue);
      expect(field.relationKind, 'belongsTo');
      expect(field.localKey, 'ownerId');
      expect(field.remoteKey, 'id');
      expect(field.targetModule, 'identity');
      expect(field.module, 'accounts');
      expect(field.foreignKey, 'ownerId');
    });

    test('fromJson with defaults', () {
      final json = _CountingFieldMap({
        'id': 2,
        'name': 'email',
        'type': 'String',
      });
      final field = LuxoField.fromJson(json);
      expect(json.reads, lessThanOrEqualTo(json.length));
      expect(field.id, 2);
      expect(field.name, 'email');
      expect(field.type, 'String');
      expect(field.nullable, isFalse);
      expect(field.isList, isFalse);
      expect(field.relation, isFalse);
      expect(field.typeName, isNull);
      expect(field.relationKind, isNull);
      expect(field.localKey, isNull);
      expect(field.remoteKey, isNull);
      expect(field.targetModule, isNull);
      expect(field.module, isNull);
      expect(field.foreignKey, isNull);
    });

    test('plain Go schema fields also carry the source type name', () {
      final json = _CountingFieldMap({
        'id': 3,
        'name': 'owner',
        'type': 'Int',
        'typeName': 'Int',
      });
      final field = LuxoField.fromJson(json);
      expect(json.reads, lessThanOrEqualTo(json.length));
      expect(field.typeName, 'Int');
      expect(field.primaryKey, isFalse);
      expect(field.directives, isEmpty);
    });

    test('a three-key field still requires id, name and type', () {
      const plain = {'id': 2, 'name': 'email', 'type': 'String'};
      for (final missing in plain.keys) {
        final json = {...plain, 'module': 'accounts'}..remove(missing);
        expect(() => LuxoField.fromJson(json), throwsA(isA<TypeError>()));
      }
    });

    test('preserves the module of a federated scalar', () {
      final field = LuxoField.fromJson({
        'id': 1,
        'name': 'rank',
        'type': 'Int',
        'module': 'directory',
      });
      expect(field.module, 'directory');
      expect(field.relation, isFalse);
      expect(field.foreignKey, isNull);
    });
  });

  group('LuxoModel', () {
    test('preserves via paths alongside ordinary list relation fields', () {
      final model = LuxoModel.fromJson({
        'name': 'Account',
        'module': 'accounts',
        'fields': [
          {
            'id': 3,
            'name': 'teams',
            'type': 'Model',
            'typeName': 'Team',
            'isList': true,
            'relation': true,
            'relationKind': 'via',
            'localKey': 'id',
            'targetModule': 'accounts',
          },
        ],
        'viaPaths': {
          'teams': {'collection': 'memberships', 'member': 'team'},
        },
      });
      expect(model.module, 'accounts');
      expect(model.fields.single.relation, isTrue);
      expect(model.fields.single.isList, isTrue);
      expect(model.fields.single.relationKind, 'via');
      expect(model.fields.single.localKey, 'id');
      expect(model.fields.single.remoteKey, isNull);
      expect(model.fields.single.targetModule, 'accounts');
      expect(model.viaPaths['teams']!.collection, 'memberships');
      expect(model.viaPaths['teams']!.member, 'team');
      final team = LuxoModel.fromJson({'name': 'Team', 'fields': []});
      expect(team.module, isNull);
      expect(team.viaPaths, isEmpty);
    });

    test('preserves computed source metadata without changing fields', () {
      final model = LuxoModel.fromJson({
        'name': 'User',
        'fields': [
          {'id': 1, 'name': 'postCount', 'type': 'Int'},
        ],
        'computedSources': {
          'postCount': {'model': 'Post', 'module': 'blog'},
          'localCount': {'model': 'Local'},
        },
      });
      expect(model.computedSources['postCount']!.model, 'Post');
      expect(model.computedSources['postCount']!.module, 'blog');
      expect(model.computedSources['localCount']!.module, '');
      expect(model.fields.single.type, 'Int');
      expect(
        LuxoModel.fromJson({'name': 'Plain', 'fields': []}).computedSources,
        isEmpty,
      );
    });
    test('fromJson', () {
      final json = {
        'name': 'User',
        'usage': 'output',
        'fields': [
          {'id': 1, 'name': 'id', 'type': 'Int'},
          {'id': 2, 'name': 'name', 'type': 'String'},
        ],
      };
      final model = LuxoModel.fromJson(json);
      expect(model.name, equals('User'));
      expect(model.usage, TypeUsage.output);
      expect(model.fields.length, equals(2));
      expect(model.fields[0].name, equals('id'));
    });
  });

  group('Selected', () {
    test('distinguishes unselected, selected null, and selected value', () {
      const absent = Selected<String?>.unselected();
      const selectedNull = Selected<String?>.value(null);
      const selectedValue = Selected<String?>.value('Luxo');

      expect(absent.isSelected, isFalse);
      expect(() => absent.value, throwsStateError);
      expect(selectedNull.isSelected, isTrue);
      expect(selectedNull.value, isNull);
      expect(selectedValue.value, 'Luxo');
    });
  });

  group('LuxoAPI', () {
    test('preserves explicit root nullability independently of list shape', () {
      for (final list in [false, true]) {
        for (final nullable in [false, true]) {
          final api = LuxoAPI.fromJson({
            'id': 1,
            'name': 'optional',
            'module': 'test',
            'returnType': 'Int',
            'returnList': list,
            'returnNullable': nullable,
          });
          expect(api.returnNullable, nullable);
          expect(api.returnList, list);
        }
      }
    });
    test('fromJson with all fields', () {
      final json = {
        'id': 1,
        'name': 'getUser',
        'module': 'user',
        'returnType': 'User',
        'returnList': true,
        'paginated': true,
        'defaultPageSize': 50,
        'params': [
          {'id': 1, 'name': 'userId', 'type': 'Int'},
        ],
      };
      final api = LuxoAPI.fromJson(json);
      expect(api.id, equals(1));
      expect(api.name, equals('getUser'));
      expect(api.module, equals('user'));
      expect(api.returnType, equals('User'));
      expect(api.returnList, isTrue);
      expect(api.paginated, isTrue);
      expect(api.defaultPageSize, equals(50));
      expect(api.params.length, equals(1));
      expect(api.params[0].name, equals('userId'));
    });

    test('fromJson with defaults', () {
      final json = {'id': 2, 'name': 'listPosts', 'module': 'post'};
      final api = LuxoAPI.fromJson(json);
      expect(api.returnType, isNull);
      expect(api.returnList, isFalse);
      expect(api.returnNullable, isFalse);
      expect(api.paginated, isFalse);
      expect(api.defaultPageSize, isNull);
      expect(api.params, isEmpty);
    });
  });

  group('LuxoEnum', () {
    test('fromJson', () {
      final json = {
        'name': 'Status',
        'values': ['Active', 'Inactive', 'Pending'],
      };
      final e = LuxoEnum.fromJson(json);
      expect(e.name, equals('Status'));
      expect(e.values, equals(['Active', 'Inactive', 'Pending']));
    });
  });

  group('LuxoSchema', () {
    test('reads declaration metadata and defaults from introspection', () {
      final schema = LuxoSchema.fromJson({
        'models': {
          'Team': {
            'name': 'Team',
            'description': 'Team description',
            'directives': ['noTime'],
            'fields': [
              {
                'id': 1,
                'name': 'id',
                'type': 'Int',
                'primaryKey': true,
                'description': 'Identifier',
                'directives': ['id'],
              },
              {'id': 2, 'name': 'memberCount', 'type': 'Int', 'computed': true},
              {'id': 3, 'name': 'name', 'type': 'String'},
            ],
          },
        },
        'apis': {
          'browse': {
            'id': 1,
            'name': 'browse',
            'module': 'club',
            'description': 'Browse teams',
            'directives': ['paginate', 'deprecated'],
            'deprecated': true,
            'deprecatedReason': 'Use search',
            'paginated': true,
            'defaultPageSize': 50,
            'query': {
              'filters': [
                {
                  'field': 'id',
                  'type': 'Int',
                  'operators': ['eq'],
                },
              ],
              'sorters': ['id'],
            },
          },
          'search': {'id': 2, 'name': 'search', 'module': 'club'},
        },
        'enums': {
          'State': {
            'name': 'State',
            'module': 'club',
            'description': 'Team status',
            'values': ['OPEN'],
          },
        },
        'types': {
          'Input': {
            'name': 'Input',
            'module': 'club',
            'description': 'Team filter',
            'directives': ['test'],
            'fields': [],
          },
        },
        'sealeds': {
          'Result': {
            'name': 'Result',
            'description': 'Team search result',
            'variants': [
              {
                'id': 1,
                'name': 'Match',
                'description': 'Team found',
                'fields': [
                  {
                    'id': 1,
                    'name': 'id',
                    'type': 'Int',
                    'description': 'Team ID',
                  },
                ],
              },
            ],
          },
        },
      });
      final team = schema.models['Team']!;
      expect(team.description, 'Team description');
      expect(team.directives, ['noTime']);
      expect(team.fields[0].primaryKey, isTrue);
      expect(team.fields[0].description, 'Identifier');
      expect(team.fields[0].directives, ['id']);
      expect(team.fields[1].computed, isTrue);
      expect(team.fields[2].primaryKey, isFalse);
      expect(team.fields[2].computed, isFalse);
      expect(team.fields[2].description, isNull);
      expect(team.fields[2].directives, isEmpty);
      final browse = schema.apis['browse']!;
      expect(browse.description, 'Browse teams');
      expect(browse.directives, ['paginate', 'deprecated']);
      expect(browse.deprecated, isTrue);
      expect(browse.deprecatedReason, 'Use search');
      expect(browse.defaultPageSize, 50);
      expect(browse.query!.filters.single.operators, ['eq']);
      expect(browse.query!.sorters, ['id']);
      final search = schema.apis['search']!;
      expect(search.deprecated, isFalse);
      expect(search.deprecatedReason, isNull);
      expect(search.defaultPageSize, isNull);
      expect(search.description, isNull);
      expect(search.directives, isEmpty);
      expect(schema.enums['State']!.module, 'club');
      expect(schema.enums['State']!.description, 'Team status');
      expect(schema.types['Input']!.module, 'club');
      expect(schema.types['Input']!.description, 'Team filter');
      expect(schema.types['Input']!.directives, ['test']);
      final match = schema.sealeds['Result']!.variants.single;
      expect(match.description, 'Team found');
      expect(match.fields.single.description, 'Team ID');
    });

    test('fromJson with all sections', () {
      final json = {
        'models': {
          'User': {
            'name': 'User',
            'fields': [
              {'id': 1, 'name': 'id', 'type': 'Int'},
            ],
          },
        },
        'apis': {
          'getUser': {'id': 1, 'name': 'getUser', 'module': 'user'},
        },
        'enums': {
          'Status': {
            'name': 'Status',
            'values': ['Active'],
          },
        },
        'types': {
          'Address': {
            'name': 'Address',
            'fields': [
              {'id': 1, 'name': 'street', 'type': 'String'},
            ],
          },
        },
      };
      final schema = LuxoSchema.fromJson(json);
      expect(schema.models.containsKey('User'), isTrue);
      expect(schema.apis.containsKey('getUser'), isTrue);
      expect(schema.enums.containsKey('Status'), isTrue);
      expect(schema.types.containsKey('Address'), isTrue);
    });

    test('fromJson with empty/null sections', () {
      final schema = LuxoSchema.fromJson({});
      expect(schema.models, isEmpty);
      expect(schema.apis, isEmpty);
      expect(schema.enums, isEmpty);
      expect(schema.types, isEmpty);
    });
  });

  group('LuxoParam', () {
    test('fromJson', () {
      final json = {'id': 3, 'name': 'limit', 'type': 'Int'};
      final param = LuxoParam.fromJson(json);
      expect(param.id, equals(3));
      expect(param.name, equals('limit'));
      expect(param.type, equals('Int'));
    });
  });

  group('LuxoTypeDecl', () {
    test('fromJson', () {
      final json = {
        'name': 'Address',
        'fields': [
          {'id': 1, 'name': 'city', 'type': 'String'},
          {'id': 2, 'name': 'zip', 'type': 'String'},
        ],
      };
      final t = LuxoTypeDecl.fromJson(json);
      expect(t.name, equals('Address'));
      expect(t.fields.length, equals(2));
    });
  });
}
