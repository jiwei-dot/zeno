FROM ubuntu:24.04

COPY node /opt/node/bin/node
COPY node_modules /opt/zeno/node_modules
COPY turn.mjs /opt/zeno/turn.mjs
RUN chmod 755 /opt/node/bin/node \
    && mkdir -p /opt/node/bin \
    && printf 'hooks=deny\nbuiltins=off\n' > /opt/zeno/ready \
    && chown -R ubuntu:ubuntu /opt/zeno
USER ubuntu
WORKDIR /tmp
ENV PATH=/opt/node/bin:$PATH
ENV NODE_PATH=/opt/zeno/node_modules
CMD ["sleep", "infinity"]
