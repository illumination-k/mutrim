---
title: "しきい値"
description: "ミューテーションスコアが低すぎる実行を失敗させる。"
---

デフォルトでは `run` はスコアにかかわらず成功する。`run -threshold 0.8` は `score` が 0.8 未満のとき、
`-threshold-covered 0.9` は `covered_score` が 0.9 未満のときに実行を失敗させる (PIT の
`mutationThreshold` / `testStrengthThreshold`、Stryker の `thresholds.break`)。いずれも
`report.json` を書き出した後にだけ失敗し、採点対象のない実行は成功する。`mutation_test` の
`threshold` 属性と `threshold_covered` 属性はこれらをそのまま渡し、ターゲットをゲートにする。
その他の出力も書き出される。シャーディング時は各シャードが自身のミュータントを検査する。
パッケージ全体のスコアにはシャードのレポートのマージが必要である。

## 失われた kill

スイートが弱くなってもスコアはしきい値を上回り続けることがある。`minimize` が冗長と判定した
テストを削除しても何も変わらないはずであり、前回のレポートに対する実行がそれを確かめる。
`-previous` を指定すると、`report.json` は `regressions` を持つ。`compared` は前回の実行が kill
し、関数が変わっておらず (同じ `func_hash`)、今回の実行で採点されたミュータントの数であり、
`mutants` はそのうち今回生存したもの (`LIVED`、`NO_COVERAGE`、`SUSPECT_EQUIVALENT`) を、`was`、
`now`、前回の `killed_by`、もう行として存在しない killer (`missing`) とともに列挙する。関数が
変わったものは比較しない。そのミュータントの意味が変わっているかもしれないからである。
`run -fail-on-regression` (および全パッケージの前回レポートに対する `mutrim test
-fail-on-regression`) は、この一覧が空でなければ出力を書き出した後に失敗する。前回のレポートが
なければ `regressions` は存在せず、このフラグは比較しなかったことを stderr に出すだけである。
比較がないことを検出力が保たれたとは読まない。

## 重要なコード

全体のスコアにかかわらず、生存ミュータントを 1 つも残せないコードがある。認証、課金、移行が
依存するチェックなどである。`gen -critical` (`mutation_test` の `critical` 属性、`mutrim test
-critical`) は `-files` と同じように照合する glob を取り、関数のドキュメントコメントの
`//mutrim:critical` はその関数を指定する。それらのミュータントは `mutants.json` と
`report.json` で `"critical": true` となる。生存した重要なミュータント (`LIVED`、`NO_COVERAGE`、
`-count-suspect` がなくても `SUSPECT_EQUIVALENT`) は `critical_survivors` に列挙され、しきい値の
有無にかかわらず、出力を書き出した後に実行を失敗させる。`totals.critical` はそれらだけで採点する。
これを許容する唯一の方法は accept すること (`mutrim accept`、`mutation_test` の `accept` 属性)
であり、その理由が記録に残る。`-sample` は重要なミュータントを決して除外しない。
