FROM public.ecr.aws/amazonlinux/amazonlinux:2023
RUN dnf install -y -q python3 openssl shadow-utils && dnf clean all \
 && groupadd -g 991 agent && useradd -u 991 -g 991 -m agent \
 && mkdir -p /opt/fixture /certs /work/project && cp /usr/bin/curl /opt/fixture/direct-client
ADD .dl/box-v0.4.1-linux-arm64.tar.gz /opt/box/
COPY fixture/box/demo-hosts.txt /certs/hosts
RUN cd /certs \
 && openssl req -x509 -newkey rsa:2048 -nodes -days 30 -keyout ca.key -out ca.pem -subj "/CN=box-sensor test CA" \
 && printf "subjectAltName=DNS:server.test,DNS:other.test$(sed 's/^/,DNS:/' hosts | tr -d '\n')\n" > ext \
 && openssl req -newkey rsa:2048 -nodes -keyout server.key -out server.csr -subj "/CN=server.test" \
 && openssl x509 -req -in server.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 30 -extfile ext -out server.pem \
 && rm ca.key && chmod 644 server.key && chown -R agent:agent /work && chmod -R a+rX /opt/box
COPY fixture/server/server.py fixture/collector/collector.py /fixture/
COPY fixture/box/ /fixture/
USER 991:991
WORKDIR /work
