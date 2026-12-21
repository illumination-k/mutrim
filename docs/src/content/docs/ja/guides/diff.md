---
title: "実行を diff に絞る"
description: "プルリクエストに関係するミュータントだけを実行する。"
---

`run -in-diff` は unified diff に関係するミュータントだけを実行する。これはプルリクエストに
必要なものである:

```bash
git diff --unified=0 --merge-base origin/main > pr.diff
go run ./cmd/mutrim run -test-bin pkg.test -mutants mutants.json -in-diff pr.diff -out report.json
```

対象範囲はコミットに関係するミュータントであり、テストごとのトレースを通じて求める。diff が追加した
行上のミュータント (`report.json` の `changed: true`)、そのいずれかに到達するテスト (変更を実行する
テスト)、そしてそれらのテストが到達するすべてのミュータントである。ミュータントはパッケージのどの
ファイルにあってもよい。コミットに関係するミュータントの大半は変更行の外にあるため (Ojdanić et al.,
TOSEM 2023)、行だけではそれらを取りこぼす。`-diff-expand=false` は行だけに絞る。

それ以外のミュータントはすべて `SKIPPED` と報告される。実行されず、どのスコアにも算入されない。

diff は新しい側だけを読む。削除された行はミュータントを持たず、コンテキスト行は diff が変更して
いないコードなので、ミュータントはその範囲が追加行と重なるときに残される。ミュータントが存在する
ことはないので、`_test.go` ファイルはスキップされる。diff のパスはミュータントのファイルとパスの
接尾辞で照合されるので、リポジトリ相対の diff は `go list` 実行の絶対パスにも、Bazel 実行の
execroot 相対パスにも一致する。

`gen` は変わらない。ミュータント ID はコンテンツハッシュなので、`mutants.json` はどちらでも同じで
あり、範囲を絞った実行は完全な実行と比較可能なままである。diff はテストバイナリのビルド元の
ソースに対して取る必要がある。mutrim はそれを検証せず、別のツリーの diff は単に誤った行を選ぶ。

Bazel では diff をパスで渡すので、ランナーはハーメティックなままである:

```bash
git diff --unified=0 --merge-base origin/main > "$PWD/pr.diff"
bazel test --test_env=MUTRIM_IN_DIFF="$PWD/pr.diff" //...:all
# the changed lines alone
bazel test --test_env=MUTRIM_IN_DIFF="$PWD/pr.diff" --test_arg=-diff-expand=false //...:all
```

パッケージのディレクトリにあり、差分が変更しているのに実行のテストソース (`-test-srcs`、
`mutation_test` の `srcs` と `extra_tests`) に含まれていないテストファイルは、どのミュータントにも
対して実行されなかったテストである。たいていは BUILD ターゲットが書き忘れたファイルである。
`report.json` はそれを `warnings` に列挙し、実行のログにも出す。`-test-srcs` がなければ何も
チェックしない。

## 差分が壊しうるテストの選択

以前の実行のトレースからは、何も変異させずに、変更が壊しうるテストも分かる。`mutrim
select-tests` はレポート、`mutants.json`、`blocks.json`、差分を読み、追加された行のミュータント、
またはその行を含む最も内側のブロックに到達する行を列挙する。`-test-srcs` を指定すると、ソースが
変わったテストやレポートにないテスト (トレースされたことがない) も加える。`run` はパッケージ自身の
トップレベルのテストに対する `-test.run` パターンである:

```bash
mutrim select-tests -mutants mutants.json -blocks blocks.json -in-diff pr.diff \
  -test-srcs "$(ls ./calc/*_test.go | paste -sd,)" report.json > selection.json
go test ./calc -run "$(jq -r .run selection.json)"
```

パッケージレベルの宣言のように、どのミュータントにもブロックにも含まれない追加行は `unmapped`
に列挙される。テストは到達する何かを通じてそれに依存しうるので、その場合はすべてのテストを実行する。
選択はレポートと同じだけしか新しくないので、定期的なフル実行でレポートを更新する。
